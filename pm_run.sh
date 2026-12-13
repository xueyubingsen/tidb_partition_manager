#!/usr/bin/env bash
set -Eeuo pipefail

usage() {
  cat <<'EOF'
用法: ./pm_run.sh 起始日期 结束日期 库名.表名 [--config FILE] [--dry-run]

示例: ./pm_run.sh 2026-12-10 2027-12-10 test_cdsp.acct_aa1

包含起止日期，逐天传给 plan create --as-of，再按返回的 plan_id 执行。
日期连续推进，不等待实际时间。首次 plan/execute 失败即停止，不自动重试。
默认真实执行，仅用于隔离测试环境；确认时须输入完整表名。
--dry-run 只生成每日预览，不落库、不执行，后续日期不会看到前一天的变更。
配置优先级: --config > TIDB_PM_CONFIG > 脚本同目录的 tidb-partition-manager.conf。
可用 PM_BINARY 指定二进制路径，用 PM_LOG_DIR 指定日志根目录。
EOF
}

die() {
  printf '[ERROR] %s\n' "$*" >&2
  exit 1
}

month_days() {
  local year=$1 month=$2
  case "$month" in
    4|6|9|11) printf '30\n' ;;
    2)
      if (( year % 400 == 0 || (year % 4 == 0 && year % 100 != 0) )); then
        printf '29\n'
      else
        printf '28\n'
      fi
      ;;
    *) printf '31\n' ;;
  esac
}

valid_date() {
  local value=$1 year month day max_day
  [[ "$value" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || return 1
  year=$((10#${value:0:4}))
  month=$((10#${value:5:2}))
  day=$((10#${value:8:2}))
  (( year > 0 && month >= 1 && month <= 12 && day >= 1 )) || return 1
  max_day=$(month_days "$year" "$month")
  (( day <= max_day ))
}

# Civil date arithmetic, independent of date(1) variants and DST.
next_date() {
  local value=$1 year month day max_day
  year=$((10#${value:0:4}))
  month=$((10#${value:5:2}))
  day=$((10#${value:8:2} + 1))
  max_day=$(month_days "$year" "$month")
  if (( day > max_day )); then
    day=1
    month=$((month + 1))
    if (( month > 12 )); then
      month=1
      year=$((year + 1))
    fi
  fi
  printf '%04d-%02d-%02d\n' "$year" "$month" "$day"
}

if [[ "${1:-}" == --help || "${1:-}" == -h ]]; then
  usage
  exit 0
fi
if (( $# < 3 )); then
  usage >&2
  exit 2
fi
start_date=$1
end_date=$2
table_name=$3
shift 3

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
config=${TIDB_PM_CONFIG:-$script_dir/tidb-partition-manager.conf}
log_dir=${PM_LOG_DIR:-$script_dir/test-output/pm-run}
dry_run=0
while (( $# )); do
  case "$1" in
    --config)
      (( $# >= 2 )) && [[ -n "$2" ]] || die "--config 缺少文件路径"
      config=$2
      shift 2
      ;;
    --dry-run) dry_run=1; shift ;;
    *) die "未知参数: $1" ;;
  esac
done

valid_date "$start_date" || die "无效起始日期: ${start_date}；要求 YYYY-MM-DD"
valid_date "$end_date" || die "无效结束日期: ${end_date}；要求 YYYY-MM-DD"
[[ "$start_date" > "$end_date" ]] && die "起始日期不能晚于结束日期"
[[ "$table_name" =~ ^[A-Za-z0-9_]+\.[A-Za-z0-9_]+$ ]] || die "表名必须是 库名.表名"
[[ -f "$config" && -r "$config" ]] || die "配置文件不存在或不可读: $config"

binary=${PM_BINARY:-}
if [[ -z "$binary" ]]; then
  binary="$script_dir/bin/tidb-partition-manager"
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64|Linux/amd64)
      [[ ! -x "${binary}-linux-amd64" ]] || binary="${binary}-linux-amd64"
      ;;
    Linux/aarch64|Linux/arm64)
      [[ ! -x "${binary}-linux-aarch64" ]] || binary="${binary}-linux-aarch64"
      ;;
  esac
  if [[ ! -x "$binary" ]]; then
    binary=$(command -v tidb-partition-manager) || die "未找到 tidb-partition-manager，请设置 PM_BINARY"
  fi
fi
[[ -f "$binary" && -x "$binary" ]] || die "二进制不可执行: $binary"

printf '[INFO] table=%s as_of=%s..%s config=%s binary=%s dry_run=%s\n' \
  "$table_name" "$start_date" "$end_date" "$config" "$binary" "$dry_run"
if (( dry_run == 0 )); then
  [[ -t 0 ]] || die "真实执行需要交互终端；仅预览请传 --dry-run"
  printf '%s\n' '[WARN] 会写入计划并真实执行分区 DDL，可能下线分区或删除归档表。仅在测试库运行。' >&2
  printf '%s\n' '[WARN] --as-of 推进的是计划日期，归档时间仍用数据库实际时钟；推进到未来日期不等于实际等过宽限期。' >&2
  printf '如确认执行，请输入完整表名 %s: ' "$table_name" >&2
  if ! IFS= read -r confirmation || [[ "$confirmation" != "$table_name" ]]; then
    printf '\n[INFO] 未确认，未生成或执行计划。\n' >&2
    exit 3
  fi
fi

umask 077
mkdir -p -- "$log_dir"
run_dir=$(mktemp -d "$log_dir/$table_name.$start_date.$end_date.XXXXXX")
summary="$run_dir/summary.tsv"
printf 'as_of\tplan_id\tstatus\texit_code\n' > "$summary"
printf '[INFO] 日志目录: %s\n' "$run_dir"

as_of=$start_date
completed=0
while :; do
  plan_log="$run_dir/$as_of.plan.stdout.log"
  plan_errors="$run_dir/$as_of.plan.stderr.log"
  execute_log="$run_dir/$as_of.execute.log"
  printf '[PLAN] as_of=%s table=%s\n' "$as_of" "$table_name"
  plan_args=(plan create "$table_name" --as-of "$as_of" --config "$config")
  if (( dry_run == 1 )); then plan_args+=(--dry-run); fi

  plan_rc=0
  "$binary" "${plan_args[@]}" 2> "$plan_errors" | tee "$plan_log" || plan_rc=$?
  cat -- "$plan_errors" >&2
  if (( plan_rc != 0 )); then
    printf '%s\t\tPLAN_FAILED\t%s\n' "$as_of" "$plan_rc" >> "$summary"
    die "plan create 失败: as_of=$as_of exit=${plan_rc}；已停止，汇总=$summary"
  fi

  if (( dry_run == 1 )); then
    printf '%s\t\tPREVIEWED\t0\n' "$as_of" >> "$summary"
  else
    # Match only the dedicated stdout record, not plan IDs in diagnostics or tables.
    if ! plan_id=$(LC_ALL=C awk '
      /^plan_id=/ { count++; if ($0 ~ /^plan_id=[1-9][0-9]*$/) id=substr($0, 9) }
      END { if (count != 1 || id == "") exit 1; print id }
    ' "$plan_log"); then
      printf '%s\t\tINVALID_PLAN_ID\t1\n' "$as_of" >> "$summary"
      die "未取得唯一有效 plan_id: as_of=${as_of}；未执行DDL，汇总=$summary"
    fi
    printf '[EXECUTE] as_of=%s plan_id=%s\n' "$as_of" "$plan_id"
    if "$binary" execute run --plan-id "$plan_id" --config "$config" 2>&1 | tee "$execute_log"; then
      printf '%s\t%s\tSUCCEEDED\t0\n' "$as_of" "$plan_id" >> "$summary"
    else
      execute_rc=$?
      printf '%s\t%s\tEXECUTE_FAILED\t%s\n' "$as_of" "$plan_id" "$execute_rc" >> "$summary"
      die "execute run 失败: as_of=$as_of plan_id=$plan_id exit=${execute_rc}；已停止，请先检查该计划，汇总=$summary"
    fi
  fi

  completed=$((completed + 1))
  [[ "$as_of" != "$end_date" ]] || break
  as_of=$(next_date "$as_of")
done

printf '[OK] 完成日期数=%s dry_run=%s 汇总=%s\n' "$completed" "$dry_run" "$summary"

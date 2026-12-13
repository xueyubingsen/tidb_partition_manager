#!/usr/bin/env bash

# 批量调用 tidb-partition-manager table create。
#
# 清单格式：每行一个库名.表名，是否分区及建表下界全部由策略决定。
#
# 示例：
#   cdsp.table1
#   cdsp.table2
#
# DDL优先位于table_ddl/库名.表名.sql。--dry-run是全局开关。
# 兼容旧清单的第2/3列，但会忽略这两列。

set -uo pipefail

usage() {
  echo "用法: $0 --as-of YYYY-MM-DD [--dry-run] [table-list.txt] [result.tsv]" >&2
}

global_dry_run=false
as_of=""
declare -a positional=()
while (( $# > 0 )); do
  case "$1" in
    --dry-run)
      global_dry_run=true
      ;;
    --as-of)
      shift
      if (( $# == 0 )); then
        echo "[ERROR] --as-of缺少参数" >&2
        exit 2
      fi
      as_of=$1
      ;;
    --as-of=*)
      as_of=${1#*=}
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      while (( $# > 0 )); do
        positional+=("$1")
        shift
      done
      break
      ;;
    -*)
      echo "[ERROR] 未知选项: $1" >&2
      usage
      exit 2
      ;;
    *)
      positional+=("$1")
      ;;
  esac
  shift
done

if (( ${#positional[@]} > 2 )); then
  usage
  exit 2
fi
if [[ ! "$as_of" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]]; then
  echo "[ERROR] 必须指定--as-of YYYY-MM-DD" >&2
  usage
  exit 2
fi

batch_mode="CREATE"
if [[ "$global_dry_run" == "true" ]]; then
  batch_mode="DRY_RUN"
fi

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
input_arg=${positional[0]:-table-create-list.txt}
if [[ "$input_arg" = /* ]]; then
  input_file=$input_arg
else
  input_file=$PWD/$input_arg
fi

result_arg=${positional[1]:-table-create-result.tsv}
if [[ "$result_arg" = /* ]]; then
  result_file=$result_arg
else
  result_file=$PWD/$result_arg
fi

binary="$script_dir/bin/tidb-partition-manager"
if [[ ! -x "$binary" ]]; then
  case "$(uname -m)" in
    x86_64|amd64) binary="$script_dir/bin/tidb-partition-manager-linux-amd64" ;;
    aarch64|arm64) binary="$script_dir/bin/tidb-partition-manager-linux-aarch64" ;;
  esac
fi
config_file="$script_dir/tidb-partition-manager.conf"

if [[ ! -r "$input_file" ]]; then
  echo "[ERROR] 清单文件不存在或不可读: $input_file" >&2
  exit 2
fi
if [[ ! -x "$binary" ]]; then
  echo "[ERROR] 程序不存在或不可执行: $binary" >&2
  exit 2
fi
if [[ ! -r "$config_file" ]]; then
  echo "[ERROR] 配置文件不存在或不可读: $config_file" >&2
  exit 2
fi

total=0
success=0
failed=0
line_no=0
declare -a created_tables=()
declare -a dry_run_tables=()
declare -a failed_tables=()
created_count=0
dry_run_count=0
failed_detail_count=0

if ! printf 'line\ttable\tpartition_source\tmode\tstatus\texit_code\tdetail\n' > "$result_file"; then
  echo "[ERROR] 无法创建结果文件: $result_file" >&2
  exit 2
fi

record_result() {
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" "$5" "$6" "$7" >> "$result_file"
}

cd -- "$script_dir" || exit 2

while IFS= read -r raw_line || [[ -n "$raw_line" ]]; do
  ((line_no += 1))
  raw_line=${raw_line%$'\r'}

  # 忽略空行及首个非空字符为#的注释行。
  trimmed=${raw_line#"${raw_line%%[![:space:]]*}"}
  if [[ -z "$trimmed" || "$trimmed" == \#* ]]; then
    continue
  fi

  table_name=""
  partition_flag=""
  start_date=""
  extra=""
  read -r table_name partition_flag start_date extra <<< "$trimmed"
  ((total += 1))

  if [[ -n "$extra" ]]; then
    echo "[ERROR] line=$line_no 字段超过3列: $raw_line" >&2
    ((failed += 1))
    failed_tables[$failed_detail_count]="$table_name (line=$line_no, 字段超过3列)"
    ((failed_detail_count += 1))
    record_result "$line_no" "$table_name" "POLICY" "VALIDATE" "FAILED" "2" "字段超过3列"
    continue
  fi
  if [[ ! "$table_name" =~ ^[A-Za-z0-9_]+\.[A-Za-z0-9_]+$ ]]; then
    echo "[ERROR] line=$line_no 表名必须是 库名.表名: $table_name" >&2
    ((failed += 1))
    failed_tables[$failed_detail_count]="$table_name (line=$line_no, 表名格式错误)"
    ((failed_detail_count += 1))
    record_result "$line_no" "$table_name" "POLICY" "VALIDATE" "FAILED" "2" "表名必须是库名.表名"
    continue
  fi

  if [[ -n "$partition_flag" || -n "$start_date" ]]; then
    echo "[WARN] line=$line_no 忽略旧清单列 partitioned=${partition_flag:-<空>} start_date=${start_date:-<空>}；以已保存策略为准" >&2
  fi

  # 分区表和非分区表统一优先从table_ddl目录读取。根目录路径仅用于
  # 兼容旧版脚本，且会打印明确告警。
  ddl_file=""
  primary_ddl="./table_ddl/${table_name}.sql"
  legacy_ddl="./${table_name}.sql"
  if [[ -r "$primary_ddl" ]]; then
    ddl_file=$primary_ddl
  elif [[ -r "$legacy_ddl" ]]; then
    ddl_file=$legacy_ddl
    echo "[WARN] line=$line_no 使用兼容DDL路径: $legacy_ddl；建议移动到$primary_ddl" >&2
  fi

  if [[ "$global_dry_run" == "true" ]]; then
    execute_mode="DRY_RUN"
  else
    execute_mode="CREATE"
  fi

  if [[ -z "$ddl_file" ]]; then
    searched_paths="$primary_ddl, $legacy_ddl"
    echo "[ERROR] line=$line_no DDL文件不存在或不可读；已查找: $searched_paths" >&2
    ((failed += 1))
    failed_tables[$failed_detail_count]="$table_name (line=$line_no, DDL文件不存在)"
    ((failed_detail_count += 1))
    record_result "$line_no" "$table_name" "POLICY" "$execute_mode" "FAILED" "2" "DDL文件不存在或不可读；已查找: $searched_paths"
    continue
  fi

  command=(
    "$binary" table create "$table_name"
    --ddl-file "$ddl_file"
    --as-of "$as_of"
  )
  if [[ "$global_dry_run" == "true" ]]; then
    command+=(--dry-run)
  fi
  command+=(--config "$config_file")

  printf '[RUN] line=%d table=%s command=' "$line_no" "$table_name"
  printf '%q ' "${command[@]}"
  printf '\n'

  if "${command[@]}"; then
    ((success += 1))
    if [[ "$execute_mode" == "DRY_RUN" ]]; then
      echo "[OK] line=$line_no table=$table_name status=DRY_RUN_SUCCESS（校验成功，尚未建表）"
      dry_run_tables[$dry_run_count]="$table_name"
      ((dry_run_count += 1))
      record_result "$line_no" "$table_name" "POLICY" "$execute_mode" "DRY_RUN_SUCCESS" "0" "校验成功，未执行建表"
    else
      echo "[OK] line=$line_no table=$table_name status=CREATE_SUCCESS"
      created_tables[$created_count]="$table_name"
      ((created_count += 1))
      record_result "$line_no" "$table_name" "POLICY" "$execute_mode" "CREATE_SUCCESS" "0" "目标表创建成功"
    fi
  else
    rc=$?
    echo "[ERROR] line=$line_no table=$table_name exit_code=$rc" >&2
    ((failed += 1))
    failed_tables[$failed_detail_count]="$table_name (line=$line_no, exit_code=$rc)"
    ((failed_detail_count += 1))
    record_result "$line_no" "$table_name" "POLICY" "$execute_mode" "FAILED" "$rc" "tidb-partition-manager执行失败"
  fi
done < "$input_file"

echo "[SUMMARY] total=$total success=$success failed=$failed"
echo "[SUMMARY] global_dry_run=$global_dry_run"
echo "[SUMMARY] 实际建表成功 ($created_count):"
if (( created_count > 0 )); then
  for item in "${created_tables[@]}"; do
    echo "  - $item"
  done
fi
echo "[SUMMARY] dry-run成功、尚未建表 ($dry_run_count):"
if (( dry_run_count > 0 )); then
  for item in "${dry_run_tables[@]}"; do
    echo "  - $item"
  done
fi
echo "[SUMMARY] 失败 ($failed_detail_count):"
if (( failed_detail_count > 0 )); then
  for item in "${failed_tables[@]}"; do
    echo "  - $item"
  done
fi
echo "[SUMMARY] 结果文件: $result_file"
if (( failed > 0 )); then
  exit 1
fi

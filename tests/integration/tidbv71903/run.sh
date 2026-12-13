#!/usr/bin/env bash
set -Eeuo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PROJECT_DIR=$(CDPATH= cd -- "$SCRIPT_DIR/../../.." && pwd)
cd "$PROJECT_DIR"
CONFIG=${1:-$PROJECT_DIR/examples/tidb-partition-manager.conf}
COLLECTION_DIR=${2:-${TPM_COLLECTION_DIR:-$HOME/Downloads/tidb_partition_manager/collection}}
DDL_DIR=${3:-${TPM_TABLE_DDL_DIR:-$HOME/Downloads/tidb_partition_manager/table_ddl}}
CLUSTER_NAME=${TPM_IT_CLUSTER_NAME:-tidbv71903}
EXECUTE=${TPM_IT_EXECUTE:-0}
KEEP_OBJECTS=${TPM_IT_KEEP_OBJECTS:-0}
RUN_TAG=${TPM_IT_RUN_TAG:-$(date '+%Y%m%d%H%M%S')}
TEST_SCHEMA="tpm_it_${RUN_TAG}"
ARCHIVE_SCHEMA="${TEST_SCHEMA}_archive"
WORK_DIR=${TPM_IT_WORK_DIR:-$PROJECT_DIR/test-output/tidbv71903/$RUN_TAG}
LOG_FILE="$WORK_DIR/run.log"
SUMMARY_FILE="$WORK_DIR/summary.csv"
POLICY_DIR="$WORK_DIR/policies"
CONVERT_DIR="$WORK_DIR/converted"
FIXTURE_DIR="$WORK_DIR/fixtures"
BINARY=${TPM_IT_BINARY:-$PROJECT_DIR/bin/tidb-partition-manager}
CONVERTER=${TPM_IT_CONVERTER:-$PROJECT_DIR/bin/sdb-policy-converter}

mkdir -p "$WORK_DIR" "$POLICY_DIR" "$CONVERT_DIR" "$FIXTURE_DIR"
touch "$LOG_FILE"

log() {
  printf '[%s] %s\n' "$(date '+%Y-%m-%d %H:%M:%S%z')" "$*" | tee -a "$LOG_FILE"
}

die() {
  log "[ERROR] $*"
  exit 1
}

record() {
  local category=$1 name=$2 status=$3 message=${4:-}
  message=${message//\"/\"\"}
  printf '"%s","%s","%s","%s"\n' "$category" "$name" "$status" "$message" >> "$SUMMARY_FILE"
}

run_case() {
  local category=$1 name=$2
  shift 2
  log "[CASE] category=$category name=$name command=$*"
  if "$@" >> "$LOG_FILE" 2>&1; then
    record "$category" "$name" PASS
  else
    record "$category" "$name" FAIL "command failed"
    return 1
  fi
}

conf_get() {
  local key=$1
  awk -F= -v wanted="$key" '
    /^[[:space:]]*#/ { next }
    {
      k=$1
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", k)
      if (k == wanted) {
        sub(/^[^=]*=/, "")
        gsub(/^[[:space:]]+|[[:space:]]+$/, "")
        value=$0
      }
    }
    END { print value }
  ' "$CONFIG"
}

require_file() {
  [[ -f "$1" ]] || die "文件不存在: $1"
}

require_dir() {
  [[ -d "$1" ]] || die "目录不存在: $1"
}

printf '"category","case","status","message"\n' > "$SUMMARY_FILE"
require_file "$CONFIG"
require_dir "$COLLECTION_DIR"
require_dir "$DDL_DIR"

for cmd in go awk find sort mysql; do
  command -v "$cmd" >/dev/null 2>&1 || die "缺少命令: $cmd"
done

if [[ ${TPM_IT_SKIP_HOST_CHECK:-0} != 1 ]]; then
  [[ $(id -un) == tidb1 ]] || die "本集成脚本必须在tidb106的tidb1账号下运行；本地只运行make test-corpus"
  command -v tiup >/dev/null 2>&1 || die "tidb1环境缺少tiup"
  run_case environment cluster_display tiup cluster display "$CLUSTER_NAME" || die "集群$CLUSTER_NAME不可用"
fi

log "project=$PROJECT_DIR config=$CONFIG collection=$COLLECTION_DIR ddl=$DDL_DIR execute=$EXECUTE"

mkdir -p "$PROJECT_DIR/.cache/go-build" "$PROJECT_DIR/.cache/go-mod"
run_case corpus go_test env \
  GOCACHE="$PROJECT_DIR/.cache/go-build" \
  GOMODCACHE="$PROJECT_DIR/.cache/go-mod" \
  TPM_COLLECTION_DIR="$COLLECTION_DIR" \
  TPM_TABLE_DDL_DIR="$DDL_DIR" \
  go test -v ./internal/converter ./internal/app || die "全语料Go回归失败"

run_case build manager env GOCACHE="$PROJECT_DIR/.cache/go-build" GOMODCACHE="$PROJECT_DIR/.cache/go-mod" go build -trimpath -o "$BINARY" ./cmd/tidb-partition-manager || die "manager构建失败"
run_case build converter env GOCACHE="$PROJECT_DIR/.cache/go-build" GOMODCACHE="$PROJECT_DIR/.cache/go-mod" go build -trimpath -o "$CONVERTER" ./cmd/sdb-policy-converter || die "converter构建失败"

converted_files=0
empty_files=0
while IFS= read -r source_file; do
  if [[ ! -s "$source_file" ]]; then
    empty_files=$((empty_files + 1))
    record corpus "$(basename -- "$source_file")" SKIP "empty file"
    continue
  fi
  name=$(basename -- "$source_file" .yaml)
  case_dir="$CONVERT_DIR/$name"
  mkdir -p "$case_dir"
  if "$CONVERTER" \
      --input "$source_file" \
      --output-dir "$POLICY_DIR" \
      --excel-output "$case_dir/mapping.xlsx" \
      --week-start MONDAY \
      --offline-grace-days 1 \
      --overwrite >> "$LOG_FILE" 2>&1; then
    record converter "$name" PASS
  else
    record converter "$name" FAIL "conversion failed"
    die "策略转换失败: $source_file"
  fi
done < <(find "$COLLECTION_DIR" -maxdepth 1 -type f -name '*.yaml' | sort)

while IFS= read -r policy_file; do
  converted_files=$((converted_files + 1))
  if "$BINARY" policy validate -f "$policy_file" --config "$CONFIG" >> "$LOG_FILE" 2>&1; then
    record policy_validate "$(basename -- "$policy_file")" PASS
  else
    record policy_validate "$(basename -- "$policy_file")" FAIL "validation failed"
    die "目标策略校验失败: $policy_file"
  fi
done < <(find "$POLICY_DIR" -maxdepth 1 -type f -name '*.yaml' | sort)
((converted_files > 0)) || die "没有生成目标策略"
log "全语料策略转换和校验完成: generated=$converted_files empty_source_files=$empty_files"

if [[ "$EXECUTE" != 1 ]]; then
  log "默认安全模式完成。设置TPM_IT_EXECUTE=1后才会在独立测试库执行TiDB集成用例。"
  log "summary=$SUMMARY_FILE log=$LOG_FILE"
  exit 0
fi

# TiDB integration uses a dedicated schema. Authentication is never accepted
# as a command-line password. Prefer a mysql_config_editor login path; otherwise
# reuse the target defaults-file from the manager configuration.
MYSQL_ARGS=()
if [[ -n ${TPM_IT_MYSQL_LOGIN_PATH:-} ]]; then
  MYSQL_ARGS+=("--login-path=$TPM_IT_MYSQL_LOGIN_PATH")
else
  target_defaults=$(conf_get target.defaults_file)
  target_host=$(conf_get target.host)
  target_port=$(conf_get target.port)
  target_user=$(conf_get target.user)
  require_file "$target_defaults"
  MYSQL_ARGS+=("--defaults-extra-file=$target_defaults")
  [[ -n "$target_host" ]] && MYSQL_ARGS+=("--host=$target_host")
  [[ -n "$target_port" ]] && MYSQL_ARGS+=("--port=$target_port")
  [[ -n "$target_user" ]] && MYSQL_ARGS+=("--user=$target_user")
fi

mysql_exec() {
  mysql "${MYSQL_ARGS[@]}" --batch --raw --skip-column-names -e "$1"
}

version=$(mysql_exec 'SELECT VERSION()') || die "无法连接TiDB"
[[ "$version" == *"TiDB-v7.1.9-"* ]] || die "目标不是预期企业版7.1.9集群: $version"
record environment tidb_version PASS "$version"

cleanup_remote() {
  local table
  if [[ "$KEEP_OBJECTS" == 1 ]]; then
    log "TPM_IT_KEEP_OBJECTS=1，保留测试库: $TEST_SCHEMA $ARCHIVE_SCHEMA"
    return
  fi
  for table in day_normal week_append month_remove quarter2_normal year5_append plain_none init_single_pmin; do
    "$BINARY" plan delete "$TEST_SCHEMA.$table" --force --config "$CONFIG" >> "$LOG_FILE" 2>&1 || true
    "$BINARY" policy delete "$TEST_SCHEMA.$table" --config "$CONFIG" >> "$LOG_FILE" 2>&1 || true
  done
  mysql_exec "DROP DATABASE IF EXISTS \`$TEST_SCHEMA\`; DROP DATABASE IF EXISTS \`$ARCHIVE_SCHEMA\`;" >> "$LOG_FILE" 2>&1 || true
}
trap cleanup_remote EXIT

mysql_exec "CREATE DATABASE \`$TEST_SCHEMA\`; CREATE DATABASE \`$ARCHIVE_SCHEMA\`;" >> "$LOG_FILE"
run_case integration metadata_init "$BINARY" init --config "$CONFIG" || die "元数据初始化失败"

write_ddl() {
  local table=$1 column_type=$2
  printf 'CREATE TABLE `%s` (`id` bigint NOT NULL, `bdate` %s NOT NULL, `payload` varchar(64), PRIMARY KEY (`id`,`bdate`)) ENGINE=InnoDB;\n' \
    "$table" "$column_type" > "$FIXTURE_DIR/$table.sql"
}

write_policy() {
  local table=$1 column_type=$2 unit=$3 count=$4 retain=$5 precreate=$6 mode=$7 start_date=${8:-}
  {
    printf 'apiVersion: partition-manager/v1\nkind: PartitionLifecyclePolicy\n\n'
    printf 'metadata:\n  name: "%s.%s"\n\n' "$TEST_SCHEMA" "$table"
    printf 'spec:\n  enabled: true\n  table:\n    schema: "%s"\n    name: "%s"\n' "$TEST_SCHEMA" "$table"
    printf '  partition:\n    type: RANGE_COLUMNS\n    column: bdate\n    columnType: %s\n    timezone: Asia/Shanghai\n' "$column_type"
    printf '    interval:\n      unit: %s\n      count: %s\n      weekStart: MONDAY\n' "$unit" "$count"
    printf '  lifecycle:\n    manageMode: %s\n    retainPartitions: %s\n    precreatePartitions: %s\n' "$mode" "$retain" "$precreate"
    [[ "$mode" != append ]] || printf '    startDate: %s\n' "$start_date"
    printf '    offlineGraceDays: 1\n    pminDataAction: BLOCK_AND_ALERT\n    pmaxDataAction: BLOCK_AND_ALERT\n    deleteApprovalRequired: false\n'
    printf '  archive:\n    schema: "%s"\n    tablePattern: "${table}__${partition}"\n' "$ARCHIVE_SCHEMA"
  } > "$FIXTURE_DIR/$table.yaml"
}

run_table_case() {
  local table=$1 column_type=$2 unit=$3 count=$4 retain=$5 precreate=$6 mode=$7 start=$8 as_of=$9
  write_ddl "$table" "$column_type"
  write_policy "$table" "$column_type" "$unit" "$count" "$retain" "$precreate" "$mode" "$start"
  run_case policy_create "$table" "$BINARY" policy create -f "$FIXTURE_DIR/$table.yaml" --config "$CONFIG"
  run_case table_create_dry_run "$table" "$BINARY" table create "$TEST_SCHEMA.$table" --ddl-file "$FIXTURE_DIR/$table.sql" --as-of "$as_of" --dry-run --config "$CONFIG"
  run_case table_create "$table" "$BINARY" table create "$TEST_SCHEMA.$table" --ddl-file "$FIXTURE_DIR/$table.sql" --as-of "$as_of" --config "$CONFIG"
  run_case precheck "$table" "$BINARY" precheck run "$TEST_SCHEMA.$table" --as-of "$as_of" --dry-run --config "$CONFIG"
  run_case plan_dry_run "$table" "$BINARY" plan create "$TEST_SCHEMA.$table" --as-of "$as_of" --dry-run --config "$CONFIG"
}

# Matrix derived from the customer corpus: all supported units, multi-period
# counts, all management modes, DATE/DATETIME/DATETIME(6).
run_table_case day_normal       DATE        DAY     1 2 2 normal 2026-10-01 2026-10-15
run_table_case week_append      'DATETIME(6)' WEEK  1 0 2 append 2026-09-28 2026-10-15
run_table_case month_remove     DATETIME    MONTH   1 2 2 remove 2026-01-01 2026-10-15
run_table_case quarter2_normal  DATE        QUARTER 2 2 2 normal 2025-01-01 2026-10-15
run_table_case year5_append     DATE        YEAR    5 0 2 append 2020-01-01 2026-10-15

# Non-partition policy: table create executes only the rewritten source DDL.
write_ddl plain_none DATE
cat > "$FIXTURE_DIR/plain_none.yaml" <<EOF
apiVersion: partition-manager/v1
kind: PartitionLifecyclePolicy
metadata:
  name: "$TEST_SCHEMA.plain_none"
spec:
  enabled: true
  table:
    schema: "$TEST_SCHEMA"
    name: plain_none
  partition:
    type: NONE
EOF
run_case policy_create plain_none "$BINARY" policy create -f "$FIXTURE_DIR/plain_none.yaml" --config "$CONFIG"
run_case table_create_dry_run plain_none "$BINARY" table create "$TEST_SCHEMA.plain_none" --ddl-file "$FIXTURE_DIR/plain_none.sql" --as-of 2026-10-15 --dry-run --config "$CONFIG"
run_case table_create plain_none "$BINARY" table create "$TEST_SCHEMA.plain_none" --ddl-file "$FIXTURE_DIR/plain_none.sql" --as-of 2026-10-15 --config "$CONFIG"

# Single-pmin initialization path used by the customer deployment standard.
write_policy init_single_pmin DATE WEEK 1 2 2 normal
run_case policy_create init_single_pmin "$BINARY" policy create -f "$FIXTURE_DIR/init_single_pmin.yaml" --config "$CONFIG"
mysql_exec "CREATE TABLE \`$TEST_SCHEMA\`.\`init_single_pmin\` (id bigint NOT NULL, bdate date NOT NULL, PRIMARY KEY(id,bdate)) PARTITION BY RANGE COLUMNS(bdate) (PARTITION pmin VALUES LESS THAN (MAXVALUE));" >> "$LOG_FILE"
run_case partition_init_dry_run init_single_pmin "$BINARY" partition init "$TEST_SCHEMA.init_single_pmin" --start-date 2026-08-31 --as-of 2026-10-15 --dry-run --config "$CONFIG"
init_output=$($BINARY partition init "$TEST_SCHEMA.init_single_pmin" --start-date 2026-08-31 --as-of 2026-10-15 --config "$CONFIG" 2>&1) || {
  printf '%s\n' "$init_output" >> "$LOG_FILE"
  die "partition init计划生成失败"
}
printf '%s\n' "$init_output" >> "$LOG_FILE"
plan_id=$(printf '%s\n' "$init_output" | sed -n 's/.*plan_id=\([0-9][0-9]*\).*/\1/p' | tail -1)
[[ -n "$plan_id" ]] || die "无法从partition init输出提取plan_id"
record partition_init init_single_pmin PASS "plan_id=$plan_id"
run_case execute_init init_single_pmin "$BINARY" execute run --plan-id "$plan_id" --config "$CONFIG"
run_case precheck_after_init init_single_pmin "$BINARY" precheck run "$TEST_SCHEMA.init_single_pmin" --as-of 2026-10-15 --dry-run --config "$CONFIG"

log "tidbv71903集成测试完成: schema=$TEST_SCHEMA summary=$SUMMARY_FILE log=$LOG_FILE"

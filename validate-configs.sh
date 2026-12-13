#!/usr/bin/env bash

set -Eeuo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly BIN_DIR="${SCRIPT_DIR}/bin"

PASS_COUNT=0
WARN_COUNT=0
FAIL_COUNT=0

TMP_POLICY=''
TMP_OUTPUT=''

cleanup() {
  [[ -z "${TMP_POLICY}" || ! -f "${TMP_POLICY}" ]] || rm -f -- "${TMP_POLICY}"
  [[ -z "${TMP_OUTPUT}" || ! -f "${TMP_OUTPUT}" ]] || rm -f -- "${TMP_OUTPUT}"
}
trap cleanup EXIT HUP INT TERM

usage() {
  cat <<'EOF'
用法:
  ./validate-configs.sh <manager.conf> [policy.yaml|policy-directory ...]

示例:
  ./validate-configs.sh ./tidb-partition-manager.conf
  ./validate-configs.sh ./tidb-partition-manager.conf ./policies
  ./validate-configs.sh ./tidb-partition-manager.conf ./policy-a.yaml ./policy-b.yaml

检查范围:
  1. 公共配置的语法、必填项、重复项和未知项
  2. metadata/target defaults-file的格式、安全权限及SSL文件
  3. SM4密钥文件的格式和安全权限
  4. 所有指定策略YAML（目录会递归扫描*.yaml和*.yml）

该脚本只进行离线检查，不连接数据库、不修改配置。
EOF
}

pass() {
  PASS_COUNT=$((PASS_COUNT + 1))
  printf '[PASS] %s\n' "$*"
}

warn() {
  WARN_COUNT=$((WARN_COUNT + 1))
  printf '[WARN] %s\n' "$*" >&2
}

fail() {
  FAIL_COUNT=$((FAIL_COUNT + 1))
  printf '[FAIL] %s\n' "$*" >&2
}

trimmed_config_value() {
  local file="$1"
  local wanted="$2"
  awk -v wanted="${wanted}" '
    function trim(s) {
      sub(/^[[:space:]]+/, "", s)
      sub(/[[:space:]]+$/, "", s)
      return s
    }
    /^[[:space:]]*($|#|;)/ { next }
    {
      pos = index($0, "=")
      if (pos == 0) next
      key = trim(substr($0, 1, pos - 1))
      if (key == wanted) {
        print trim(substr($0, pos + 1))
        exit
      }
    }
  ' "${file}"
}

ini_client_value() {
  local file="$1"
  local wanted="$2"
  awk -v wanted="${wanted}" '
    function trim(s) {
      sub(/^[[:space:]]+/, "", s)
      sub(/[[:space:]]+$/, "", s)
      return s
    }
    /^[[:space:]]*($|#|;)/ { next }
    /^[[:space:]]*\[/ {
      section = tolower(trim($0))
      in_client = (section == "[client]")
      next
    }
    in_client {
      pos = index($0, "=")
      if (pos == 0) next
      key = tolower(trim(substr($0, 1, pos - 1)))
      if (key == tolower(wanted)) {
        value = trim(substr($0, pos + 1))
        if (value ~ /^".*"$/ || value ~ /^\047.*\047$/) {
          value = substr(value, 2, length(value) - 2)
        }
        print value
        exit
      }
    }
  ' "${file}"
}

file_mode() {
  local file="$1"
  if stat -c '%a' "${file}" >/dev/null 2>&1; then
    stat -c '%a' "${file}"
  else
    stat -f '%Lp' "${file}"
  fi
}

find_binary() {
  local os arch candidate

  os="$(uname -s)"
  arch="$(uname -m)"
  case "${os}/${arch}" in
    Linux/x86_64|Linux/amd64)
      candidate="${BIN_DIR}/tidb-partition-manager-linux-amd64"
      ;;
    Linux/aarch64|Linux/arm64)
      candidate="${BIN_DIR}/tidb-partition-manager-linux-aarch64"
      ;;
    Darwin/arm64|Darwin/aarch64)
      candidate="${BIN_DIR}/tidb-partition-manager"
      ;;
    *)
      candidate=''
      ;;
  esac

  if [[ -n "${candidate}" && -x "${candidate}" ]]; then
    printf '%s\n' "${candidate}"
    return 0
  fi
  candidate="${BIN_DIR}/tidb-partition-manager"
  if [[ -x "${candidate}" ]]; then
    printf '%s\n' "${candidate}"
    return 0
  fi
  return 1
}

validate_secret_permissions() {
  local label="$1"
  local file="$2"
  local mode

  mode="$(file_mode "${file}")"
  if (( (8#${mode} & 8#077) != 0 )); then
    fail "${label}权限过宽: ${file} 当前=${mode}，要求组和其他用户无任何权限（建议chmod 600）"
  else
    pass "${label}权限安全: ${file} (${mode})"
  fi
}

validate_key_file() {
  local key_file="$1"
  local content

  if [[ -z "${key_file}" ]]; then
    fail "defaults-file使用SM4密文，但公共配置未设置security.sm4_key_file"
    return
  fi
  if [[ ! -f "${key_file}" ]]; then
    fail "SM4密钥文件不存在: ${key_file}"
    return
  fi
  if [[ ! -r "${key_file}" ]]; then
    fail "SM4密钥文件不可读: ${key_file}"
    return
  fi

  validate_secret_permissions "SM4密钥文件" "${key_file}"
  content="$(tr -d '\r\n' < "${key_file}")"
  if [[ "${content}" =~ ^SM4_KEY_V1:[A-Za-z0-9+/]{22}==$ ]]; then
    pass "SM4密钥文件格式正确: ${key_file}"
  else
    fail "SM4密钥文件格式无效: ${key_file}"
  fi
}

validate_ssl_file() {
  local defaults_file="$1"
  local option="$2"
  local path

  path="$(ini_client_value "${defaults_file}" "${option}")"
  if [[ -n "${path}" ]]; then
    if [[ -r "${path}" ]]; then
      pass "${defaults_file}: ${option}文件可读 (${path})"
    else
      fail "${defaults_file}: ${option}文件不存在或不可读 (${path})"
    fi
  fi
}

validate_defaults_file() {
  local label="$1"
  local file="$2"
  local configured_user="$3"
  local key_file="$4"
  local section_count user password ssl_mode

  if [[ -z "${file}" ]]; then
    fail "${label}.defaults_file未配置"
    return
  fi
  if [[ ! -f "${file}" ]]; then
    fail "${label} defaults-file不存在: ${file}"
    return
  fi
  if [[ ! -r "${file}" ]]; then
    fail "${label} defaults-file不可读: ${file}"
    return
  fi

  validate_secret_permissions "${label} defaults-file" "${file}"

  section_count="$(awk 'tolower($0) ~ /^[[:space:]]*\[client\][[:space:]]*$/ {n++} END {print n+0}' "${file}")"
  if [[ "${section_count}" -ne 1 ]]; then
    fail "${file}: 必须且只能有一个[client]配置段，当前=${section_count}"
    return
  fi

  user="$(ini_client_value "${file}" user)"
  password="$(ini_client_value "${file}" password)"
  ssl_mode="$(ini_client_value "${file}" ssl-mode)"
  ssl_mode="$(printf '%s' "${ssl_mode}" | tr '[:lower:]' '[:upper:]')"

  if [[ -n "${configured_user}" || -n "${user}" ]]; then
    pass "${label}用户名已配置"
  else
    fail "${label}未配置用户名（可放在公共配置或defaults-file的[client]中）"
  fi

  if [[ -z "${password}" ]]; then
    fail "${file}: [client]中缺少password或密码为空"
  elif [[ "${password}" == ENC\(SM4GCM:v1:*\) ]]; then
    if [[ "${password}" =~ ^ENC\(SM4GCM:v1:[A-Za-z0-9+/=]+\)$ ]]; then
      pass "${file}: SM4-GCM密文外层格式正确"
    else
      fail "${file}: SM4-GCM密文格式无效"
    fi
    validate_key_file "${key_file}"
  else
    warn "${file}: password仍为明文，建议使用encrypt-password.sh转换为SM4-GCM密文"
  fi

  case "${ssl_mode}" in
    ''|DISABLED|PREFERRED|REQUIRED|VERIFY_CA|VERIFY_IDENTITY)
      pass "${file}: ssl-mode=${ssl_mode:-<未设置>}"
      ;;
    *)
      fail "${file}: 不支持的ssl-mode=${ssl_mode}"
      ;;
  esac

  if [[ "${ssl_mode}" == "VERIFY_CA" || "${ssl_mode}" == "VERIFY_IDENTITY" ]]; then
    if [[ -z "$(ini_client_value "${file}" ssl-ca)" ]]; then
      fail "${file}: ssl-mode=${ssl_mode}时必须配置ssl-ca"
    fi
  fi

  validate_ssl_file "${file}" ssl-ca
  validate_ssl_file "${file}" ssl-cert
  validate_ssl_file "${file}" ssl-key
}

validate_manager_file() {
  local config_file="$1"
  local binary="$2"
  local duplicate unknown

  if [[ ! -f "${config_file}" ]]; then
    fail "公共配置文件不存在: ${config_file}"
    return
  fi
  if [[ ! -r "${config_file}" ]]; then
    fail "公共配置文件不可读: ${config_file}"
    return
  fi

  if awk '
    /^[[:space:]]*($|#|;)/ {next}
    index($0, "=") == 0 {print NR ":" $0}
  ' "${config_file}" | grep -q .; then
    fail "${config_file}: 存在不是key=value的有效行"
  else
    pass "${config_file}: 所有有效行均为key=value"
  fi

  while IFS= read -r duplicate; do
    [[ -z "${duplicate}" ]] || fail "${config_file}: 配置项重复: ${duplicate}"
  done < <(awk '
    function trim(s) {sub(/^[[:space:]]+/, "", s); sub(/[[:space:]]+$/, "", s); return s}
    /^[[:space:]]*($|#|;)/ {next}
    {
      pos=index($0, "="); if (!pos) next
      key=trim(substr($0,1,pos-1)); count[key]++
    }
    END {for (key in count) if (count[key] > 1) print key}
  ' "${config_file}")

  while IFS= read -r unknown; do
    [[ -z "${unknown}" ]] || fail "${config_file}: 未知配置项: ${unknown}"
  done < <(awk '
    function trim(s) {sub(/^[[:space:]]+/, "", s); sub(/[[:space:]]+$/, "", s); return s}
    function known(key) {
      return key == "security.sm4_key_file" ||
             key == "metadata.defaults_file" || key == "metadata.host" ||
             key == "metadata.port" || key == "metadata.user" || key == "metadata.database" ||
             key == "target.defaults_file" || key == "target.host" ||
             key == "target.port" || key == "target.user" || key == "target.database" ||
             key == "log.level" || key == "partition.init_batch_size" ||
             key == "partition.max_init_partitions"
    }
    /^[[:space:]]*($|#|;)/ {next}
    {
      pos=index($0, "="); if (!pos) next
      key=trim(substr($0,1,pos-1)); if (!known(key)) print key
    }
  ' "${config_file}")

  if grep -Eiq '^[[:space:]]*[^#;]*(^|\.)password[[:space:]]*=' "${config_file}"; then
    fail "${config_file}: 公共配置中禁止保存password，请放入defaults-file"
  else
    pass "${config_file}: 未在公共配置中发现密码"
  fi

  TMP_POLICY="$(mktemp "${TMPDIR:-/tmp}/tidb-pm-policy-check.XXXXXX")"
  TMP_OUTPUT="$(mktemp "${TMPDIR:-/tmp}/tidb-pm-config-check.XXXXXX")"
  cat > "${TMP_POLICY}" <<'EOF'
apiVersion: partition-manager/v1
kind: PartitionLifecyclePolicy
metadata:
  name: config_check.placeholder
spec:
  enabled: true
  table:
    schema: config_check
    name: placeholder
  partition:
    type: RANGE_COLUMNS
    column: bdate
    columnType: DATE
    timezone: Asia/Shanghai
    interval:
      unit: DAY
      count: 1
      weekStart: MONDAY
  lifecycle:
    manageMode: normal
    retainPartitions: 1
    precreatePartitions: 1
    offlineGraceDays: 1
    pminDataAction: BLOCK_AND_ALERT
    pmaxDataAction: BLOCK_AND_ALERT
    deleteApprovalRequired: false
  archive:
    schema: config_check_archive
    tablePattern: "${table}__${partition}"
EOF
  if "${binary}" policy validate -f "${TMP_POLICY}" --config "${config_file}" >"${TMP_OUTPUT}" 2>&1; then
    pass "${config_file}: 工具自身配置解析通过"
  else
    fail "${config_file}: 工具自身配置解析失败"
    sed 's/^/       /' "${TMP_OUTPUT}" >&2
  fi
  rm -f -- "${TMP_POLICY}" "${TMP_OUTPUT}"
  TMP_POLICY=''
  TMP_OUTPUT=''
}

validate_policy_file() {
  local binary="$1"
  local config_file="$2"
  local policy_file="$3"

  if [[ ! -r "${policy_file}" ]]; then
    fail "策略文件不可读: ${policy_file}"
    return
  fi

  TMP_OUTPUT="$(mktemp "${TMPDIR:-/tmp}/tidb-pm-policy-output.XXXXXX")"
  if "${binary}" policy validate -f "${policy_file}" --config "${config_file}" >"${TMP_OUTPUT}" 2>&1; then
    pass "策略校验通过: ${policy_file}"
  else
    fail "策略校验失败: ${policy_file}"
    sed 's/^/       /' "${TMP_OUTPUT}" >&2
  fi
  rm -f -- "${TMP_OUTPUT}"
  TMP_OUTPUT=''
}

main() {
  if [[ $# -eq 0 || "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
    usage
    [[ $# -gt 0 ]] && exit 0
    exit 2
  fi

  local config_file="$1"
  shift

  local binary
  binary="$(find_binary)" || {
    printf '[ERROR] 未在%s下找到与当前平台匹配的主程序\n' "${BIN_DIR}" >&2
    exit 2
  }
  printf '[INFO] 使用程序: %s\n' "${binary}"

  validate_manager_file "${config_file}" "${binary}"
  if [[ ! -r "${config_file}" ]]; then
    printf '\n[SUMMARY] PASS=%d WARN=%d FAIL=%d\n' "${PASS_COUNT}" "${WARN_COUNT}" "${FAIL_COUNT}"
    exit 1
  fi

  local key_file metadata_defaults target_defaults metadata_user target_user
  key_file="$(trimmed_config_value "${config_file}" security.sm4_key_file)"
  metadata_defaults="$(trimmed_config_value "${config_file}" metadata.defaults_file)"
  target_defaults="$(trimmed_config_value "${config_file}" target.defaults_file)"
  metadata_user="$(trimmed_config_value "${config_file}" metadata.user)"
  target_user="$(trimmed_config_value "${config_file}" target.user)"

  validate_defaults_file metadata "${metadata_defaults}" "${metadata_user}" "${key_file}"
  validate_defaults_file target "${target_defaults}" "${target_user}" "${key_file}"

  local policy_input policy_file
  local -a policy_files=()
  for policy_input in "$@"; do
    if [[ -d "${policy_input}" ]]; then
      while IFS= read -r -d '' policy_file; do
        policy_files+=("${policy_file}")
      done < <(find "${policy_input}" -type f \( -name '*.yaml' -o -name '*.yml' \) -print0 | sort -z)
    elif [[ -f "${policy_input}" ]]; then
      policy_files+=("${policy_input}")
    else
      fail "策略路径不存在: ${policy_input}"
    fi
  done

  if [[ $# -gt 0 && ${#policy_files[@]} -eq 0 ]]; then
    warn "指定的路径中没有找到.yaml或.yml策略文件"
  fi
  if [[ ${#policy_files[@]} -gt 0 ]]; then
    for policy_file in "${policy_files[@]}"; do
      validate_policy_file "${binary}" "${config_file}" "${policy_file}"
    done
  fi

  if [[ ${#policy_files[@]} -eq 0 ]]; then
    printf '[INFO] 未指定策略文件，本次仅检查公共配置、defaults-file和SM4密钥\n'
  else
    printf '[INFO] 已检查策略文件: %d个\n' "${#policy_files[@]}"
  fi

  printf '\n[SUMMARY] PASS=%d WARN=%d FAIL=%d\n' "${PASS_COUNT}" "${WARN_COUNT}" "${FAIL_COUNT}"
  if [[ ${FAIL_COUNT} -gt 0 ]]; then
    exit 1
  fi
}

main "$@"

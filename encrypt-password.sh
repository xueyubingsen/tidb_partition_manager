#!/usr/bin/env bash

set -Eeuo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly BIN_DIR="${SCRIPT_DIR}/bin"

usage() {
  cat <<'EOF'
用法:
  ./encrypt-password.sh <key-file>

示例:
  ./encrypt-password.sh ./secret/sm4.key
EOF
}

die() {
  printf '[ERROR] %s\n' "$*" >&2
  exit 1
}

find_binary() {
  local os arch
  local -a candidates=()

  os="$(uname -s)"
  arch="$(uname -m)"

  case "${os}/${arch}" in
    Linux/x86_64|Linux/amd64)
      candidates+=("${BIN_DIR}/tidb-partition-manager-linux-amd64")
      ;;
    Linux/aarch64|Linux/arm64)
      candidates+=("${BIN_DIR}/tidb-partition-manager-linux-aarch64")
      ;;
    Darwin/arm64|Darwin/aarch64)
      candidates+=("${BIN_DIR}/tidb-partition-manager")
      ;;
    *)
      ;;
  esac

  candidates+=("${BIN_DIR}/tidb-partition-manager")

  local candidate
  for candidate in "${candidates[@]}"; do
    if [[ -x "${candidate}" ]]; then
      printf '%s\n' "${candidate}"
      return 0
    fi
  done

  return 1
}

main() {
  if [[ $# -ne 1 ]] || [[ "${1:-}" == "-h" ]] || [[ "${1:-}" == "--help" ]]; then
    usage
    [[ $# -eq 1 ]] && exit 0
    exit 2
  fi

  local key_file="$1"
  [[ -f "${key_file}" ]] || die "密钥文件不存在: ${key_file}"
  [[ -r "${key_file}" ]] || die "密钥文件不可读: ${key_file}"
  [[ -t 0 ]] || die "请在交互式终端中执行，以便安全输入明文密码"

  local binary
  binary="$(find_binary)" || die "未在 ${BIN_DIR} 下找到与当前平台匹配的可执行文件"

  local db_password=''
  cleanup() {
    db_password=''
    unset db_password
  }
  trap cleanup EXIT HUP INT TERM

  IFS= read -r -s -p "请输入明文密码: " db_password || {
    printf '\n' >&2
    die "未读取到密码"
  }
  printf '\n' >&2
  [[ -n "${db_password}" ]] || die "密码不能为空"

  printf '[INFO] 使用程序: %s\n' "${binary}" >&2
  printf '%s' "${db_password}" | "${binary}" crypto encrypt \
    --key-file "${key_file}" \
    --password-stdin
}

main "$@"

#!/usr/bin/env bash

# tidb-partition-manager 一键部署脚本。
#
# 推荐在tidb106上将部署包解压到临时目录后执行。脚本会：
#   1. 自动选择Linux AMD64/AArch64二进制。
#   2. 将程序和辅助脚本安装到/approot/tidb_partition_manager。
#   3. 交互式读取数据库密码，仅落盘SM4-GCM密文。
#   4. 生成自包含配置、离线校验配置，并可选初始化元数据表。

set -Eeuo pipefail

readonly SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

INSTALL_DIR="/approot/tidb_partition_manager"
RECONFIGURE=false
SKIP_INIT=false
ASSUME_YES=false
INSTALL_ONLY=false

META_HOST_DEFAULT="tidb106.tailac05f2.ts.net"
META_PORT_DEFAULT="4000"
META_USER_DEFAULT="partition_manager"
META_DATABASE_DEFAULT="partition_manager"
TARGET_HOST_DEFAULT="tidb106.tailac05f2.ts.net"
TARGET_PORT_DEFAULT="4000"
TARGET_USER_DEFAULT="partition_manager"
SSL_MODE_DEFAULT="DISABLED"

usage() {
  cat <<'EOF'
用法:
  ./deploy-tidb106.sh [选项]

选项:
  --install-dir DIR   安装目录，默认/approot/tidb_partition_manager
  --reconfigure      重新生成连接配置（会先备份原配置）
  --install-only     仅安装程序和辅助脚本，不生成配置、不连库
  --skip-init        不执行元数据表初始化
  --yes              对非密码确认项接受默认值
  -h, --help          显示帮助

安全说明:
  数据库密码不支持通过命令行或环境变量传入。首次部署时必须在
  交互式终端中隐藏输入，脚本只保存SM4-GCM密文。
EOF
}

log() {
  printf '[INFO] %s\n' "$*"
}

warn() {
  printf '[WARN] %s\n' "$*" >&2
}

die() {
  printf '[ERROR] %s\n' "$*" >&2
  exit 1
}

cleanup() {
  meta_password=''
  target_password=''
  encrypted_meta=''
  encrypted_target=''
  unset meta_password target_password encrypted_meta encrypted_target
}
trap cleanup EXIT HUP INT TERM

while (( $# > 0 )); do
  case "$1" in
    --install-dir)
      shift
      (( $# > 0 )) || die "--install-dir缺少参数"
      INSTALL_DIR=$1
      ;;
    --install-dir=*)
      INSTALL_DIR=${1#*=}
      ;;
    --reconfigure)
      RECONFIGURE=true
      ;;
    --install-only)
      INSTALL_ONLY=true
      ;;
    --skip-init)
      SKIP_INIT=true
      ;;
    --yes)
      ASSUME_YES=true
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "未知选项: $1"
      ;;
  esac
  shift
done

[[ "$(uname -s)" == "Linux" ]] || die "该部署脚本只支持Linux"
[[ "$INSTALL_DIR" == /* ]] || die "--install-dir必须是绝对路径"
if [[ "$INSTALL_ONLY" != "true" ]]; then
  [[ -t 0 ]] || die "首次配置需要交互式终端，不能从管道或后台执行"
fi

case "$(uname -m)" in
  x86_64|amd64)
    ARCH="amd64"
    ;;
  aarch64|arm64)
    ARCH="aarch64"
    ;;
  *)
    die "不支持的CPU架构: $(uname -m)"
    ;;
esac

SOURCE_MANAGER="${SCRIPT_DIR}/bin/tidb-partition-manager-linux-${ARCH}"
SOURCE_CONVERTER="${SCRIPT_DIR}/bin/sdb-policy-converter-linux-${ARCH}"
[[ -x "$SOURCE_MANAGER" ]] || die "部署包缺少可执行文件: $SOURCE_MANAGER"
[[ -x "$SOURCE_CONVERTER" ]] || die "部署包缺少可执行文件: $SOURCE_CONVERTER"

for required_file in encrypt-password.sh validate-configs.sh batch-table-create.sh README.md; do
  [[ -r "${SCRIPT_DIR}/${required_file}" ]] || die "部署包缺少文件: ${required_file}"
done

create_install_root() {
  local run_user run_group
  run_user="$(id -un)"
  run_group="$(id -gn)"

  if [[ -d "$INSTALL_DIR" ]]; then
    [[ -w "$INSTALL_DIR" ]] || die "安装目录已存在但当前用户不可写: $INSTALL_DIR"
    return
  fi

  if mkdir -p -- "$INSTALL_DIR" 2>/dev/null; then
    return
  fi

  command -v sudo >/dev/null 2>&1 || die "无权创建$INSTALL_DIR，且系统不存在sudo"
  log "请输入sudo凭据以创建安装目录"
  sudo install -d -m 0750 -o "$run_user" -g "$run_group" "$INSTALL_DIR"
}

create_install_root
mkdir -p -- \
  "$INSTALL_DIR/bin" \
  "$INSTALL_DIR/conf" \
  "$INSTALL_DIR/secret" \
  "$INSTALL_DIR/table_ddl" \
  "$INSTALL_DIR/logs" \
  "$INSTALL_DIR/backup"

# 客户旧环境使用tidb-policy，新安装使用policies。两者存在时优先沿用
# 已有tidb-policy，避免将已投入使用的策略分散到两个目录。
if [[ -d "$INSTALL_DIR/tidb-policy" ]]; then
  POLICY_DIR="$INSTALL_DIR/tidb-policy"
else
  POLICY_DIR="$INSTALL_DIR/policies"
  mkdir -p -- "$POLICY_DIR"
fi

BACKUP_STAMP="$(date '+%Y%m%d_%H%M%S')"
BACKUP_DIR="$INSTALL_DIR/backup/$BACKUP_STAMP"
backup_existing() {
  local item relative
  local copied=false
  for relative in \
    tidb-partition-manager.conf \
    conf/meta.cnf \
    conf/target.cnf \
    secret/sm4.key \
    bin/tidb-partition-manager \
    bin/sdb-policy-converter \
    deploy-tidb106.sh \
    encrypt-password.sh \
    validate-configs.sh \
    batch-table-create.sh; do
    item="$INSTALL_DIR/$relative"
    if [[ -e "$item" ]]; then
      mkdir -p -- "$BACKUP_DIR/$(dirname -- "$relative")"
      cp -p -- "$item" "$BACKUP_DIR/$relative"
      copied=true
    fi
  done
  if [[ "$copied" == "true" ]]; then
    log "已备份原有文件到: $BACKUP_DIR"
  else
    rmdir -- "$BACKUP_DIR" 2>/dev/null || true
  fi
}
backup_existing

install_file() {
  local mode=$1
  local source=$2
  local destination=$3
  if [[ -e "$destination" && "$source" -ef "$destination" ]]; then
    chmod "$mode" "$destination"
  else
    install -m "$mode" "$source" "$destination"
  fi
}

install_file 0750 "$SOURCE_MANAGER" "$INSTALL_DIR/bin/tidb-partition-manager"
install_file 0750 "$SOURCE_MANAGER" "$INSTALL_DIR/bin/tidb-partition-manager-linux-${ARCH}"
install_file 0750 "$SOURCE_CONVERTER" "$INSTALL_DIR/bin/sdb-policy-converter"
install_file 0750 "$SOURCE_CONVERTER" "$INSTALL_DIR/bin/sdb-policy-converter-linux-${ARCH}"
install_file 0750 "$SCRIPT_DIR/deploy-tidb106.sh" "$INSTALL_DIR/deploy-tidb106.sh"
install_file 0750 "$SCRIPT_DIR/encrypt-password.sh" "$INSTALL_DIR/encrypt-password.sh"
install_file 0750 "$SCRIPT_DIR/validate-configs.sh" "$INSTALL_DIR/validate-configs.sh"
install_file 0750 "$SCRIPT_DIR/batch-table-create.sh" "$INSTALL_DIR/batch-table-create.sh"
install_file 0640 "$SCRIPT_DIR/README.md" "$INSTALL_DIR/README.md"

if [[ -d "$SCRIPT_DIR/examples" && ! "$SCRIPT_DIR/examples" -ef "$INSTALL_DIR/examples" ]]; then
  mkdir -p -- "$INSTALL_DIR/examples"
  find "$SCRIPT_DIR/examples" -maxdepth 1 -type f \( -name '*.yaml' -o -name '*.sql' -o -name '*.txt' \) \
    -exec install -m 0640 '{}' "$INSTALL_DIR/examples/" \;
fi

MANAGER="$INSTALL_DIR/bin/tidb-partition-manager"
CONFIG_FILE="$INSTALL_DIR/tidb-partition-manager.conf"
META_DEFAULTS="$INSTALL_DIR/conf/meta.cnf"
TARGET_DEFAULTS="$INSTALL_DIR/conf/target.cnf"
KEY_FILE="$INSTALL_DIR/secret/sm4.key"

log "已安装${ARCH}程序: $MANAGER"
manager_help="$("$MANAGER" --help 2>&1 || true)"
printf '%s\n' "$manager_help" | sed -n '1,2p'

if [[ "$INSTALL_ONLY" == "true" ]]; then
  configuration_status='PENDING'
  if [[ -r "$CONFIG_FILE" && -r "$META_DEFAULTS" && -r "$TARGET_DEFAULTS" && -r "$KEY_FILE" ]]; then
    configuration_status='CONFIGURED'
  fi
  manifest="$INSTALL_DIR/deploy-info.txt"
  {
    printf 'deployed_at=%s\n' "$(date '+%Y-%m-%d %H:%M:%S %z')"
    printf 'deployed_by=%s\n' "$(id -un)"
    printf 'hostname=%s\n' "$(hostname)"
    printf 'architecture=%s\n' "$ARCH"
    printf 'install_dir=%s\n' "$INSTALL_DIR"
    printf 'configuration_status=%s\n' "$configuration_status"
    if command -v sha256sum >/dev/null 2>&1; then
      printf 'manager_sha256=%s\n' "$(sha256sum "$MANAGER" | awk '{print $1}')"
      printf 'converter_sha256=%s\n' "$(sha256sum "$INSTALL_DIR/bin/sdb-policy-converter" | awk '{print $1}')"
    fi
  } > "$manifest"
  chmod 0640 "$manifest"
  if [[ "$configuration_status" == 'CONFIGURED' ]]; then
    cat <<EOF

[OK] 程序和辅助脚本已安装，现有数据库连接配置已保留。
EOF
  else
    cat <<EOF

[OK] 程序和辅助脚本已安装，未生成数据库连接配置。
请使用$(id -un)用户在交互式终端执行：
  cd $INSTALL_DIR
  ./deploy-tidb106.sh --reconfigure
EOF
  fi
  exit 0
fi

prompt_default() {
  local variable_name=$1
  local prompt_text=$2
  local default_value=$3
  local value=''

  if [[ "$ASSUME_YES" == "true" ]]; then
    value=$default_value
  else
    IFS= read -r -p "${prompt_text} [${default_value}]: " value
    value=${value:-$default_value}
  fi
  printf -v "$variable_name" '%s' "$value"
}

confirm_default_yes() {
  local prompt_text=$1
  local answer=''
  if [[ "$ASSUME_YES" == "true" ]]; then
    return 0
  fi
  IFS= read -r -p "${prompt_text} [Y/n]: " answer
  [[ -z "$answer" || "$answer" =~ ^[Yy]$ ]]
}

validate_host() {
  [[ "$1" =~ ^[A-Za-z0-9._:-]+$ ]] || die "主机名包含不允许的字符: $1"
}

validate_port() {
  [[ "$1" =~ ^[0-9]+$ ]] && (( 10#$1 >= 1 && 10#$1 <= 65535 )) || die "端口无效: $1"
}

validate_user() {
  [[ "$1" =~ ^[A-Za-z0-9_@.-]+$ ]] || die "用户名包含不允许的字符: $1"
}

validate_database() {
  [[ "$1" =~ ^[A-Za-z0-9_]+$ ]] || die "元数据库名只能包含字母、数字和下划线: $1"
}

read_password_twice() {
  local label=$1
  local first=''
  local second=''
  IFS= read -r -s -p "请输入${label}数据库密码: " first
  printf '\n' >&2
  [[ -n "$first" ]] || die "${label}数据库密码不能为空"
  IFS= read -r -s -p "请再次输入${label}数据库密码: " second
  printf '\n' >&2
  [[ "$first" == "$second" ]] || die "${label}两次输入的密码不一致"
  REPLY_PASSWORD=$first
  first=''
  second=''
}

write_defaults_file() {
  local destination=$1
  local user=$2
  local encrypted_password=$3
  local ssl_mode=$4
  local ssl_ca=$5
  local temporary

  temporary="$(mktemp "$INSTALL_DIR/conf/.defaults.XXXXXX")"
  chmod 0600 "$temporary"
  {
    printf '[client]\n'
    printf 'user=%s\n' "$user"
    printf 'password=%s\n' "$encrypted_password"
    printf 'ssl-mode=%s\n' "$ssl_mode"
    if [[ -n "$ssl_ca" ]]; then
      printf 'ssl-ca=%s\n' "$ssl_ca"
    fi
  } > "$temporary"
  mv -f -- "$temporary" "$destination"
  chmod 0600 "$destination"
}

complete_config_exists=false
if [[ -r "$CONFIG_FILE" && -r "$META_DEFAULTS" && -r "$TARGET_DEFAULTS" && -r "$KEY_FILE" ]]; then
  complete_config_exists=true
fi

configure=true
if [[ "$complete_config_exists" == "true" && "$RECONFIGURE" != "true" ]]; then
  if confirm_default_yes "检测到完整的现有配置，是否直接复用"; then
    configure=false
  fi
fi

if [[ "$configure" == "true" ]]; then
  prompt_default meta_host "元数据库主机" "$META_HOST_DEFAULT"
  prompt_default meta_port "元数据库端口" "$META_PORT_DEFAULT"
  prompt_default meta_user "元数据库用户" "$META_USER_DEFAULT"
  prompt_default meta_database "元数据库名" "$META_DATABASE_DEFAULT"
  prompt_default target_host "被管理TiDB主机" "$TARGET_HOST_DEFAULT"
  prompt_default target_port "被管理TiDB端口" "$TARGET_PORT_DEFAULT"
  prompt_default target_user "被管理TiDB用户" "$TARGET_USER_DEFAULT"
  prompt_default ssl_mode "MySQL SSL模式(DISABLED/VERIFY_CA/VERIFY_IDENTITY)" "$SSL_MODE_DEFAULT"
  ssl_mode="$(printf '%s' "$ssl_mode" | tr '[:lower:]' '[:upper:]')"

  validate_host "$meta_host"
  validate_port "$meta_port"
  validate_user "$meta_user"
  validate_database "$meta_database"
  validate_host "$target_host"
  validate_port "$target_port"
  validate_user "$target_user"
  case "$ssl_mode" in
    DISABLED)
      ssl_ca=''
      ;;
    VERIFY_CA|VERIFY_IDENTITY)
      prompt_default ssl_ca "SSL CA证书绝对路径" "$INSTALL_DIR/conf/ca.pem"
      [[ "$ssl_ca" == /* ]] || die "SSL CA证书必须使用绝对路径"
      [[ -r "$ssl_ca" ]] || die "SSL CA证书不存在或不可读: $ssl_ca"
      ;;
    *)
      die "不支持的SSL模式: $ssl_mode"
      ;;
  esac

  if [[ ! -f "$KEY_FILE" ]]; then
    "$MANAGER" crypto keygen --key-file "$KEY_FILE"
  fi
  chmod 0600 "$KEY_FILE"

  read_password_twice "元数据库"
  meta_password=$REPLY_PASSWORD
  REPLY_PASSWORD=''

  if [[ "$meta_host" == "$target_host" && "$meta_port" == "$target_port" && "$meta_user" == "$target_user" ]] \
    && confirm_default_yes "目标库是否复用元数据库密码"; then
    target_password=$meta_password
  else
    read_password_twice "目标库"
    target_password=$REPLY_PASSWORD
    REPLY_PASSWORD=''
  fi

  encrypted_meta="$(printf '%s' "$meta_password" | "$MANAGER" crypto encrypt \
    --key-file "$KEY_FILE" --password-stdin)"
  encrypted_target="$(printf '%s' "$target_password" | "$MANAGER" crypto encrypt \
    --key-file "$KEY_FILE" --password-stdin)"
  [[ "$encrypted_meta" == ENC\(SM4GCM:* ]] || die "元数据库密码加密输出格式异常"
  [[ "$encrypted_target" == ENC\(SM4GCM:* ]] || die "目标库密码加密输出格式异常"

  write_defaults_file "$META_DEFAULTS" "$meta_user" "$encrypted_meta" "$ssl_mode" "$ssl_ca"
  write_defaults_file "$TARGET_DEFAULTS" "$target_user" "$encrypted_target" "$ssl_mode" "$ssl_ca"

  temporary_config="$(mktemp "$INSTALL_DIR/.manager.conf.XXXXXX")"
  chmod 0640 "$temporary_config"
  {
    printf '# tidb-partition-manager自包含配置，请勿在此文件中写明文密码。\n'
    printf 'security.sm4_key_file=%s\n\n' "$KEY_FILE"
    printf 'metadata.defaults_file=%s\n' "$META_DEFAULTS"
    printf 'metadata.host=%s\n' "$meta_host"
    printf 'metadata.port=%s\n' "$meta_port"
    printf 'metadata.user=%s\n' "$meta_user"
    printf 'metadata.database=%s\n\n' "$meta_database"
    printf 'target.defaults_file=%s\n' "$TARGET_DEFAULTS"
    printf 'target.host=%s\n' "$target_host"
    printf 'target.port=%s\n' "$target_port"
    printf 'target.user=%s\n\n' "$target_user"
    printf 'log.level=INFO\n\n'
    printf 'partition.init_batch_size=128\n'
    printf 'partition.max_init_partitions=2048\n'
  } > "$temporary_config"
  mv -f -- "$temporary_config" "$CONFIG_FILE"
  chmod 0640 "$CONFIG_FILE"

  cleanup
  log "已生成配置: $CONFIG_FILE"
else
  log "复用现有配置: $CONFIG_FILE"
fi

log "开始离线校验公共配置、defaults-file和SM4密钥"
"$INSTALL_DIR/validate-configs.sh" "$CONFIG_FILE"

if ! command -v mysql >/dev/null 2>&1; then
  warn "未在PATH中找到mysql客户端；配置已完成，但工具运行前必须安装MySQL客户端"
  SKIP_INIT=true
fi

if [[ "$SKIP_INIT" != "true" ]]; then
  if confirm_default_yes "是否立即连接tidbv71903并初始化元数据表"; then
    log "开始初始化元数据表"
    "$MANAGER" init --config "$CONFIG_FILE"
  else
    SKIP_INIT=true
  fi
fi

if [[ "$SKIP_INIT" == "true" ]]; then
  warn "未执行元数据表初始化，后续请执行: $MANAGER init --config $CONFIG_FILE"
fi

manifest="$INSTALL_DIR/deploy-info.txt"
{
  printf 'deployed_at=%s\n' "$(date '+%Y-%m-%d %H:%M:%S %z')"
  printf 'deployed_by=%s\n' "$(id -un)"
  printf 'hostname=%s\n' "$(hostname)"
  printf 'architecture=%s\n' "$ARCH"
  printf 'install_dir=%s\n' "$INSTALL_DIR"
  if command -v sha256sum >/dev/null 2>&1; then
    printf 'manager_sha256=%s\n' "$(sha256sum "$MANAGER" | awk '{print $1}')"
    printf 'converter_sha256=%s\n' "$(sha256sum "$INSTALL_DIR/bin/sdb-policy-converter" | awk '{print $1}')"
  fi
} > "$manifest"
chmod 0640 "$manifest"

cat <<EOF

[OK] tidb-partition-manager部署完成
  集群:       tidbv71903
  安装目录:   $INSTALL_DIR
  主程序:     $MANAGER
  公共配置:   $CONFIG_FILE
  策略目录:   $POLICY_DIR
  DDL目录:    $INSTALL_DIR/table_ddl
  部署信息:   $manifest

常用检查:
  cd $INSTALL_DIR
  ./validate-configs.sh ./tidb-partition-manager.conf $POLICY_DIR
  ./bin/tidb-partition-manager policy list --config ./tidb-partition-manager.conf
EOF

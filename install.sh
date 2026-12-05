#!/bin/sh
#
# xhttp-node 一键安装脚本
#
# 支持：
#   curl -fsSL https://raw.githubusercontent.com/Atticus6/xhttp-node/main/install.sh | sudo bash
#   curl -fsSL ... | sudo bash -s -- --master node.example.com:9091 --id n_xxx --key <KEY>
#
# 环境变量：
#   XHTTP_NODE_REPO       GitHub 仓库，默认 Atticus6/xhttp-node
#   XHTTP_NODE_VERSION    release tag，默认 latest
#   XHTTP_NODE_MASTER     主节点 TCP 地址
#   XHTTP_NODE_ID         节点 ID
#   XHTTP_NODE_KEY        通讯密钥
#   XHTTP_NODE_NAME       节点名称
#   XHTTP_NODE_BIN        二进制路径，默认 /usr/local/bin/xhttp-node
#
set -eu

REPO="${XHTTP_NODE_REPO:-Atticus6/xhttp-node}"
VERSION="${XHTTP_NODE_VERSION:-latest}"
BIN="${XHTTP_NODE_BIN:-/usr/local/bin/xhttp-node}"
CONFIG_DIR="${XHTTP_NODE_CONFIG_DIR:-/etc/xhttp-node}"
ENV_FILE="$CONFIG_DIR/node.env"
SERVICE_NAME="${XHTTP_NODE_SERVICE:-xhttp-node}"
RUN_USER="${XHTTP_NODE_USER:-xhttp-node}"
RUN_GROUP="${XHTTP_NODE_GROUP:-$RUN_USER}"
STATE_DIR="${XHTTP_NODE_STATE_DIR:-/var/lib/xhttp-node}"
MASTER="${XHTTP_NODE_MASTER:-}"
NODE_ID="${XHTTP_NODE_ID:-}"
NODE_KEY="${XHTTP_NODE_KEY:-}"
NODE_NAME="${XHTTP_NODE_NAME:-}"
ALLOW_PRIVATE="${XHTTP_NODE_ALLOW_PRIVATE:-false}"
MAX_SESSIONS="${XHTTP_NODE_MAX_SESSIONS:-256}"
LOCAL_BINARY=""
NO_SERVICE=0
UNINSTALL=0

say()  { printf '%s\n' "$*"; }
warn() { printf '警告: %s\n' "$*" >&2; }
die()  { printf '错误: %s\n' "$*" >&2; exit 1; }

fetch_stdout() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO- "$1"
  else
    die "需要 curl 或 wget"
  fi
}

fetch_file() {
  if command -v curl >/dev/null 2>&1; then
    curl -fL --retry 3 --connect-timeout 15 -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1"
  else
    die "需要 curl 或 wget"
  fi
}

group_exists() {
  if command -v getent >/dev/null 2>&1; then
    getent group "$1" >/dev/null 2>&1
  else
    grep -q "^$1:" /etc/group 2>/dev/null
  fi
}

usage() {
  cat <<'EOF'
xhttp-node 安装脚本

用法：
  install.sh [选项]

选项：
  --master HOST:PORT   主节点 TCP 地址，例如 node.example.com:9091
  --id ID              节点 ID，由主节点后台创建
  --key KEY            通讯密钥（32 字节 Base64）
  --name NAME          节点名称，默认主机名
  --allow-private      允许访问内网/回环目标（默认关闭）
  --max-sessions N     最大并发会话数，默认 256
  --version TAG        指定 release，默认 latest
  --repo OWNER/REPO    GitHub 仓库，默认 Atticus6/xhttp-node
  --binary PATH        使用本地二进制，跳过下载
  --no-service         只安装，不创建/启动 systemd 服务
  --uninstall          停止服务并删除程序、配置和系统用户
  --help               显示帮助

示例：
  curl -fsSL https://raw.githubusercontent.com/Atticus6/xhttp-node/main/install.sh | sudo bash
  curl -fsSL ... | sudo bash -s -- --master node.example.com:9091 --id n_xxx --key "$NODE_KEY"
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --master) MASTER="${2:-}"; shift 2 ;;
    --id) NODE_ID="${2:-}"; shift 2 ;;
    --key) NODE_KEY="${2:-}"; shift 2 ;;
    --name) NODE_NAME="${2:-}"; shift 2 ;;
    --allow-private) ALLOW_PRIVATE=true; shift ;;
    --max-sessions) MAX_SESSIONS="${2:-}"; shift 2 ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    --repo) REPO="${2:-}"; shift 2 ;;
    --binary) LOCAL_BINARY="${2:-}"; shift 2 ;;
    --no-service) NO_SERVICE=1; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    --help|-h) usage; exit 0 ;;
    *) die "未知参数: $1（--help 查看用法）" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "请使用 root 运行，例如：curl ... | sudo bash"

if [ "$UNINSTALL" -eq 1 ]; then
  if command -v systemctl >/dev/null 2>&1; then
    systemctl stop "$SERVICE_NAME" 2>/dev/null || true
    systemctl disable "$SERVICE_NAME" 2>/dev/null || true
  fi
  rm -f "/etc/systemd/system/$SERVICE_NAME.service" "$BIN"
  rm -rf "$CONFIG_DIR"
  if command -v systemctl >/dev/null 2>&1; then systemctl daemon-reload || true; fi
  if [ "$RUN_USER" != "root" ] && id "$RUN_USER" >/dev/null 2>&1; then
    if command -v userdel >/dev/null 2>&1; then userdel "$RUN_USER" 2>/dev/null || true; fi
  fi
  if [ "$RUN_GROUP" != "root" ] && group_exists "$RUN_GROUP"; then
    if command -v groupdel >/dev/null 2>&1; then groupdel "$RUN_GROUP" 2>/dev/null || true; fi
  fi
  say "已卸载 xhttp-node（保留 $STATE_DIR）"
  exit 0
fi

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    armv7l|armv7|armhf|armv8l) echo armv7 ;;
    i386|i486|i586|i686|x86) echo 386 ;;
    riscv64) echo riscv64 ;;
    loongarch64|loong64) echo loong64 ;;
    *) die "不支持的 CPU 架构: $(uname -m)" ;;
  esac
}
ARCH="$(detect_arch)"
[ "$(uname -s)" = "Linux" ] || die "当前脚本只支持 Linux"

if [ -n "$LOCAL_BINARY" ]; then
  [ -f "$LOCAL_BINARY" ] || die "本地二进制不存在: $LOCAL_BINARY"
else
  if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
    die "需要 curl 或 wget"
  fi
  if [ "$VERSION" = "latest" ]; then
    api="https://api.github.com/repos/$REPO/releases/latest"
    json="$(fetch_stdout "$api")" || die "读取最新版本失败，可用 --version 指定版本"
    VERSION="$(printf '%s' "$json" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
    [ -n "$VERSION" ] || die "没有找到 release，可用 --version 指定版本"
  fi
fi

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT INT TERM

install_file() {
  src="$1"
  dst="$2"
  if command -v install >/dev/null 2>&1; then
    install -m 0755 "$src" "$dst"
  else
    cp "$src" "$dst"
    chmod 0755 "$dst"
  fi
}

install_binary() {
  if [ -n "$LOCAL_BINARY" ]; then
    install_file "$LOCAL_BINARY" "$BIN"
    say "已安装本地二进制: $LOCAL_BINARY -> $BIN"
    return
  fi
  asset="xhttp-node_linux_${ARCH}.tar.gz"
  base="${XHTTP_NODE_BASE_URL:-https://github.com/$REPO/releases/download/$VERSION}"
  say "下载 $asset ($VERSION)..."
  fetch_file "$base/$asset" "$TMP/$asset" || die "下载失败: $base/$asset"
  if fetch_file "$base/SHA256SUMS" "$TMP/SHA256SUMS" 2>/dev/null; then
    line="$(grep " $asset\$" "$TMP/SHA256SUMS" || true)"
    if [ -n "$line" ]; then
      if command -v sha256sum >/dev/null 2>&1; then
        (cd "$TMP" && printf '%s\n' "$line" | sha256sum -c -) || die "校验失败"
      elif command -v shasum >/dev/null 2>&1; then
        (cd "$TMP" && printf '%s\n' "$line" | shasum -a 256 -c -) || die "校验失败"
      else
        warn "没有 sha256sum/shasum，跳过校验"
      fi
    fi
  else
    warn "未找到 SHA256SUMS，跳过校验"
  fi
  tar -xzf "$TMP/$asset" -C "$TMP"
  [ -f "$TMP/xhttp-node" ] || die "压缩包内没有 xhttp-node"
  install_file "$TMP/xhttp-node" "$BIN"
  say "已安装: $BIN"
}

mkdir -p "$(dirname "$BIN")"
install_binary

if ! group_exists "$RUN_GROUP"; then
  if command -v groupadd >/dev/null 2>&1; then
    groupadd --system "$RUN_GROUP" 2>/dev/null || true
  fi
fi
if ! id "$RUN_USER" >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd --system --gid "$RUN_GROUP" --home-dir "$STATE_DIR" --shell /usr/sbin/nologin "$RUN_USER" 2>/dev/null || true
  elif command -v adduser >/dev/null 2>&1; then
    adduser -S -H -h "$STATE_DIR" -s /sbin/nologin -G "$RUN_GROUP" "$RUN_USER" 2>/dev/null || true
  fi
fi
if ! id "$RUN_USER" >/dev/null 2>&1; then
  warn "无法创建系统用户 $RUN_USER，将使用 root 运行"
  RUN_USER=root
  RUN_GROUP=root
fi
mkdir -p "$CONFIG_DIR" "$STATE_DIR"
chown "$RUN_USER:$RUN_GROUP" "$STATE_DIR" 2>/dev/null || true
chmod 0750 "$STATE_DIR" 2>/dev/null || true

can_prompt() {
  [ -r /dev/tty ] && [ -w /dev/tty ] && [ -t 1 ]
}
if [ -z "$MASTER" ]; then
  if can_prompt; then
    printf '主节点 TCP 地址（例如 node.example.com:9091）: ' >/dev/tty
    read -r MASTER </dev/tty
  else
    die "缺少 --master 或 XHTTP_NODE_MASTER"
  fi
fi
if [ -z "$NODE_ID" ]; then
  if can_prompt; then
    printf '节点 ID: ' >/dev/tty
    read -r NODE_ID </dev/tty
  else
    die "缺少 --id 或 XHTTP_NODE_ID"
  fi
fi
if [ -z "$NODE_KEY" ]; then
  if can_prompt; then
    printf '通讯密钥: ' >/dev/tty
    if command -v stty >/dev/null 2>&1; then stty -echo </dev/tty 2>/dev/null || true; fi
    read -r NODE_KEY </dev/tty
    if command -v stty >/dev/null 2>&1; then stty echo </dev/tty 2>/dev/null || true; fi
    printf '\n' >/dev/tty
  else
    die "缺少 --key 或 XHTTP_NODE_KEY"
  fi
fi
if [ -z "$NODE_NAME" ]; then
  NODE_NAME="$(hostname 2>/dev/null || echo xhttp-node)"
fi
case "$MASTER" in
  *:*) ;;
  *) die "master 必须是 host:port 格式" ;;
esac
case "$NODE_ID" in
  ''|*[!A-Za-z0-9_.:-]*) die "节点 ID 只能包含字母、数字、_ . : -" ;;
esac
if [ "${#NODE_ID}" -gt 128 ]; then die "节点 ID 不能超过 128 字节"; fi
NODE_KEY="$(printf '%s' "$NODE_KEY" | tr -d '\r\n')"
case "$NODE_KEY" in
  *[!A-Za-z0-9+/=_-]*) die "通讯密钥包含非法字符" ;;
esac
key_no_pad="$(printf '%s' "$NODE_KEY" | tr -d '=')"
if [ "${#key_no_pad}" -ne 43 ]; then
  die "通讯密钥长度不正确，应为 32 字节 Base64（43 字符，不含 padding）"
fi
case "$MAX_SESSIONS" in
  ''|*[!0-9]*) die "max-sessions 必须是正整数" ;;
esac

umask 027
{
  printf 'NODE_MASTER=%s\n' "$MASTER"
  printf 'NODE_ID=%s\n' "$NODE_ID"
  printf 'NODE_NAME=%s\n' "$NODE_NAME"
  printf 'NODE_KEY=%s\n' "$NODE_KEY"
  printf 'NODE_ALLOW_PRIVATE=%s\n' "$ALLOW_PRIVATE"
  printf 'NODE_MAX_SESSIONS=%s\n' "$MAX_SESSIONS"
} > "$ENV_FILE"
chown "root:$RUN_GROUP" "$ENV_FILE" 2>/dev/null || true
chmod 0640 "$ENV_FILE"
say "已写入配置: $ENV_FILE"

if [ "$NO_SERVICE" -eq 1 ]; then
  say "已跳过 systemd。手动运行："
  say "  $BIN"
  say "配置：$ENV_FILE"
  exit 0
fi

if ! command -v systemctl >/dev/null 2>&1 || [ ! -d /run/systemd/system ]; then
  warn "当前系统未运行 systemd，已安装二进制和配置，但未创建服务"
  say "手动运行：$BIN"
  exit 0
fi

cat > "/etc/systemd/system/$SERVICE_NAME.service" <<EOF
[Unit]
Description=xhttp-node NodeLink child agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$RUN_USER
Group=$RUN_GROUP
EnvironmentFile=$ENV_FILE
ExecStart=$BIN
Restart=always
RestartSec=3
LimitNOFILE=65535
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=$STATE_DIR

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now "$SERVICE_NAME"
say "服务已启动: systemctl status $SERVICE_NAME"
say "查看日志: journalctl -u $SERVICE_NAME -f"

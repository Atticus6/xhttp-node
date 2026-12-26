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
#   XHTTP_NODE_BBR        是否尝试开启 BBR：auto/1/0，默认 auto（容器内跳过）
#   SSL_DOMAIN            启用 HTTPS 并自动申请证书的域名
#   ACME_EMAIL            ACME 账户邮箱（可选）
#   XHTTP_NODE_TG_SECRET  Telegram Web Proxy 密钥（可选，32 位 hex 或 dd/ee/ef 开头的 34 位 hex）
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
SSL_DOMAIN="${SSL_DOMAIN:-${XHTTP_NODE_SSL_DOMAIN:-}}"
ACME_EMAIL="${ACME_EMAIL:-}"
TG_SECRET="${XHTTP_NODE_TG_SECRET:-${NODE_TG_SECRET:-}}"
BBR_MODE="${XHTTP_NODE_BBR:-auto}"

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
  --ssl-domain DOMAIN  启用 HTTPS，监听 80/443 并自动申请证书
  --acme-email EMAIL   ACME 账户邮箱（可选）
  --tg-secret SECRET   启用 Telegram Web Proxy（32 位 hex 或 dd/ee/ef 开头的 34 位 hex）
  --bbr                尝试开启 BBR（默认裸机自动开启）
  --no-bbr             不修改 BBR 设置
  --no-service         只安装，不创建/启动服务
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
    --ssl-domain) SSL_DOMAIN="${2:-}"; shift 2 ;;
    --acme-email) ACME_EMAIL="${2:-}"; shift 2 ;;
    --tg-secret) TG_SECRET="${2:-}"; shift 2 ;;
    --bbr) BBR_MODE=1; shift ;;
    --no-bbr) BBR_MODE=0; shift ;;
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
  if command -v rc-service >/dev/null 2>&1 && [ -x "/etc/init.d/$SERVICE_NAME" ]; then
    rc-service "$SERVICE_NAME" stop 2>/dev/null || true
    if command -v rc-update >/dev/null 2>&1; then
      rc-update del "$SERVICE_NAME" default 2>/dev/null || true
    fi
  fi
  rm -f "/etc/systemd/system/$SERVICE_NAME.service" "/etc/init.d/$SERVICE_NAME" "$BIN"
  rm -rf "$CONFIG_DIR"
  if command -v systemctl >/dev/null 2>&1; then systemctl daemon-reload || true; fi
  if [ "$RUN_USER" != "root" ] && id "$RUN_USER" >/dev/null 2>&1; then
    if command -v userdel >/dev/null 2>&1; then
      userdel "$RUN_USER" 2>/dev/null || true
    elif command -v deluser >/dev/null 2>&1; then
      deluser "$RUN_USER" 2>/dev/null || true
    fi
  fi
  if [ "$RUN_GROUP" != "root" ] && group_exists "$RUN_GROUP"; then
    if command -v groupdel >/dev/null 2>&1; then
      groupdel "$RUN_GROUP" 2>/dev/null || true
    elif command -v delgroup >/dev/null 2>&1; then
      delgroup "$RUN_GROUP" 2>/dev/null || true
    fi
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

is_container() {
  [ -f /.dockerenv ] && return 0
  [ -f /run/.containerenv ] && return 0
  grep -qE 'docker|kubepods|containerd|lxc|podman' /proc/1/cgroup 2>/dev/null && return 0
  return 1
}

enable_bbr() {
  [ -r /proc/sys/net/ipv4/tcp_congestion_control ] || { warn "无法读取内核 BBR 状态，跳过"; return 0; }
  available="$(cat /proc/sys/net/ipv4/tcp_available_congestion_control 2>/dev/null || true)"
  case " $available " in
    *" bbr "*) ;;
    *)
      if command -v modprobe >/dev/null 2>&1; then
        modprobe tcp_bbr 2>/dev/null || true
        available="$(cat /proc/sys/net/ipv4/tcp_available_congestion_control 2>/dev/null || true)"
      fi
      ;;
  esac
  case " $available " in
    *" bbr "*) ;;
    *) warn "当前内核未提供 BBR（tcp_available_congestion_control=$available），跳过"; return 0 ;;
  esac

  mkdir -p /etc/sysctl.d
  cat > /etc/sysctl.d/99-xhttp-node-bbr.conf <<'EOF'
net.core.default_qdisc=fq
net.ipv4.tcp_congestion_control=bbr
EOF
  if command -v sysctl >/dev/null 2>&1; then
    sysctl -p /etc/sysctl.d/99-xhttp-node-bbr.conf >/dev/null 2>&1 || {
      sysctl -w net.core.default_qdisc=fq >/dev/null 2>&1 || warn "设置 fq 失败"
      sysctl -w net.ipv4.tcp_congestion_control=bbr >/dev/null 2>&1 || warn "设置 BBR 失败"
    }
  fi
  if [ -f /etc/alpine-release ] && [ -w /etc/sysctl.conf ]; then
    grep -q '^net.core.default_qdisc=fq' /etc/sysctl.conf 2>/dev/null || printf 'net.core.default_qdisc=fq\n' >> /etc/sysctl.conf
    grep -q '^net.ipv4.tcp_congestion_control=bbr' /etc/sysctl.conf 2>/dev/null || printf 'net.ipv4.tcp_congestion_control=bbr\n' >> /etc/sysctl.conf
  fi
  current="$(cat /proc/sys/net/ipv4/tcp_congestion_control 2>/dev/null || true)"
  if [ "$current" = "bbr" ]; then
    say "BBR 已启用（拥塞控制: bbr，队列: $(cat /proc/sys/net/core/default_qdisc 2>/dev/null || echo unknown)）"
  else
    warn "BBR 未生效（当前: ${current:-unknown}）"
  fi
}

case "$BBR_MODE" in
  auto|AUTO|"")
    if is_container; then
      say "检测到容器环境，跳过 BBR 设置"
    else
      enable_bbr
    fi
    ;;
  1|true|TRUE|yes|YES|on|ON)
    if is_container; then warn "容器内可能无法修改宿主机 BBR，仍尝试设置"; fi
    enable_bbr
    ;;
  0|false|FALSE|no|NO|off|OFF)
    say "已跳过 BBR 设置"
    ;;
  *)
    warn "未知 XHTTP_NODE_BBR=$BBR_MODE，跳过 BBR 设置"
    ;;
esac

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
  elif command -v addgroup >/dev/null 2>&1; then
    addgroup -S "$RUN_GROUP" 2>/dev/null || true
  fi
fi
if ! id "$RUN_USER" >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd --system --gid "$RUN_GROUP" --home-dir "$STATE_DIR" --shell /usr/sbin/nologin "$RUN_USER" 2>/dev/null || true
  elif command -v adduser >/dev/null 2>&1; then
    adduser -S -D -H -h "$STATE_DIR" -s /sbin/nologin -G "$RUN_GROUP" "$RUN_USER" 2>/dev/null || true
  fi
fi
if ! id "$RUN_USER" >/dev/null 2>&1; then
  warn "无法创建系统用户 $RUN_USER，将使用 root 运行"
  RUN_USER=root
  RUN_GROUP=root
fi
mkdir -p "$CONFIG_DIR" "$STATE_DIR" "$STATE_DIR/acme"
chown "$RUN_USER:$RUN_GROUP" "$STATE_DIR" "$STATE_DIR/acme" 2>/dev/null || true
chmod 0750 "$STATE_DIR" 2>/dev/null || true
chmod 0700 "$STATE_DIR/acme" 2>/dev/null || true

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

SSL_DOMAIN="$(printf '%s' "$SSL_DOMAIN" | tr 'A-Z' 'a-z' | tr -d '\r\n' | sed 's/\.$//')"
ACME_EMAIL="$(printf '%s' "$ACME_EMAIL" | tr -d '\r\n')"
if [ -n "$SSL_DOMAIN" ]; then
  case "$SSL_DOMAIN" in
    *://*|*/*|*:*|*' '*) die "SSL_DOMAIN 必须是纯域名，例如 node.example.com" ;;
    *.*) ;;
    *) die "SSL_DOMAIN 必须是完整域名" ;;
  esac
  if command -v ss >/dev/null 2>&1; then
    for p in 80 443 8080; do
      if ss -lnt 2>/dev/null | grep -qE "[:.]$p$"; then
        warn "端口 $p 已被占用，SSL_DOMAIN 可能无法启动；请先停止占用该端口的服务"
      fi
    done
  fi
fi

umask 027
{
  printf 'NODE_MASTER=%s\n' "$MASTER"
  printf 'NODE_ID=%s\n' "$NODE_ID"
  printf 'NODE_NAME=%s\n' "$NODE_NAME"
  printf 'NODE_KEY=%s\n' "$NODE_KEY"
  printf 'NODE_ALLOW_PRIVATE=%s\n' "$ALLOW_PRIVATE"
  printf 'NODE_MAX_SESSIONS=%s\n' "$MAX_SESSIONS"
  if [ -n "$SSL_DOMAIN" ]; then
    printf 'SSL_DOMAIN=%s\n' "$SSL_DOMAIN"
    printf 'NODE_XHTTP_ENABLED=true\n'
    printf 'NODE_XHTTP_TLS=true\n'
    printf 'NODE_PUBLIC_PORT=443\n'
    printf 'NODE_HTTP_LISTEN=:80\n'
    printf 'NODE_HTTPS_LISTEN=:443\n'
    printf 'NODE_ACME_CACHE=%s\n' "$STATE_DIR/acme"
    if [ -n "$ACME_EMAIL" ]; then
      printf 'ACME_EMAIL=%s\n' "$ACME_EMAIL"
    fi
  fi
  if [ -n "$TG_SECRET" ]; then
    printf 'NODE_TG_SECRET=%s\n' "$TG_SECRET"
  fi
} > "$ENV_FILE"
chown "root:$RUN_GROUP" "$ENV_FILE" 2>/dev/null || true
chmod 0640 "$ENV_FILE"
say "已写入配置: $ENV_FILE"

if [ "$NO_SERVICE" -eq 1 ]; then
  say "已跳过服务安装。手动运行："
  say "  $BIN"
  say "配置：$ENV_FILE"
  exit 0
fi

ensure_bind_caps() {
  [ -n "$SSL_DOMAIN" ] || return 1
  if ! command -v setcap >/dev/null 2>&1; then
    if command -v apk >/dev/null 2>&1; then
      apk add --no-cache libcap >/dev/null 2>&1 || true
    fi
  fi
  if command -v setcap >/dev/null 2>&1; then
    if setcap cap_net_bind_service=+ep "$BIN" 2>/dev/null; then
      say "已授予 $BIN CAP_NET_BIND_SERVICE"
      return 0
    fi
  fi
  return 1
}

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  CAPS=""
  if [ -n "$SSL_DOMAIN" ]; then
    CAPS="AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE"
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
$CAPS

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --now "$SERVICE_NAME"
  say "服务已启动: systemctl status $SERVICE_NAME"
  say "查看日志: journalctl -u $SERVICE_NAME -f"
  exit 0
fi

if command -v rc-service >/dev/null 2>&1 && { [ -d /run/openrc ] || [ -f /etc/alpine-release ]; }; then
  SERVICE_USER="$RUN_USER:$RUN_GROUP"
  if [ -n "$SSL_DOMAIN" ]; then
    if ! ensure_bind_caps; then
      warn "无法设置 CAP_NET_BIND_SERVICE，OpenRC 服务将以 root 运行以便监听 80/443"
      SERVICE_USER="root:root"
    fi
  fi
  touch "/var/log/$SERVICE_NAME.log" 2>/dev/null || true
  chown "$RUN_USER:$RUN_GROUP" "/var/log/$SERVICE_NAME.log" 2>/dev/null || true
  cat > "/etc/init.d/$SERVICE_NAME" <<EOF
#!/sbin/openrc-run
name="$SERVICE_NAME"
description="xhttp-node NodeLink child agent"
command="$BIN"
command_user="$SERVICE_USER"
command_background=true
pidfile="/run/\$RC_SVCNAME.pid"
output_log="/var/log/$SERVICE_NAME.log"
error_log="/var/log/$SERVICE_NAME.log"

depend() {
  need net
  after firewall
}

start_pre() {
  checkpath --directory --mode 0750 --owner "$RUN_USER:$RUN_GROUP" "$STATE_DIR"
  if [ -r "$ENV_FILE" ]; then
    while IFS= read -r line || [ -n "\$line" ]; do
      case "\$line" in
        ""|'#'*) continue ;;
      esac
      key="\${line%%=*}"
      [ "\$key" != "\$line" ] || continue
      value="\${line#*=}"
      case "\$key" in
        *[!A-Za-z0-9_]*) continue ;;
      esac
      export "\$key=\$value"
    done < "$ENV_FILE"
  fi
}
EOF
  chmod 0755 "/etc/init.d/$SERVICE_NAME"
  if command -v rc-update >/dev/null 2>&1; then
    rc-update add "$SERVICE_NAME" default 2>/dev/null || true
  fi
  if rc-service "$SERVICE_NAME" status >/dev/null 2>&1; then
    rc-service "$SERVICE_NAME" restart
  else
    rc-service "$SERVICE_NAME" start
  fi
  say "服务已启动: rc-service $SERVICE_NAME status"
  say "查看日志: tail -f /var/log/$SERVICE_NAME.log"
  exit 0
fi

warn "当前系统未运行 systemd/OpenRC，已安装二进制和配置，但未创建服务"
say "手动运行：$BIN"

# xhttp-node

[![CI](https://github.com/Atticus6/xhttp-node/actions/workflows/ci.yml/badge.svg)](https://github.com/Atticus6/xhttp-node/actions/workflows/ci.yml)

`xhttp-node` 是 xhttp-server 的子节点落地 Agent。

它主动连接主节点的 TCP 端口，使用通讯密钥完成 NodeLink 握手，然后接收主节点发来的目标连接请求，在本机拨号并转发原始字节。

- 不需要 WireGuard
- 不需要公钥文件
- 不需要子节点有公网 IP
- 不需要 root 或 TUN（启用 `SSL_DOMAIN` 时需监听 80/443，安装脚本会使用 capabilities 或 root）
- 不解析 VLESS/XHTTP
- 用户认证和流量统计全部留在主节点
- 纯 TCP + Noise，不使用 HTTP/WebSocket/TLS 外层
- 静态编译，支持绝大多数 Linux
- 纯 Linux 可选自动申请 Let's Encrypt 证书并直接监听 80/443
- 裸机安装时默认尝试开启 BBR（容器内跳过）

## 架构

```text
客户端
  │  VLESS + XHTTP
  ▼
主节点 xhttp-server
  │  XHTTP / VLESS / 认证 / 流量统计
  │
  │  NodeLink：TCP 9091 + Noise
  ▼
子节点 xhttp-node
  │  只拨号目标 + 转发字节
  ▼
目标网站
```

主节点负责解密、认证、选择节点和计费；子节点只作为网络落地机。

> 本仓库只包含子节点 Agent。主节点 `xhttp-server` 已实现 NodeLink 服务端（9091/TCP + Noise），子节点连接后即可作为落地机使用。

## 一键安装

交互式安装：

```bash
curl -fsSL https://raw.githubusercontent.com/Atticus6/xhttp-node/main/install.sh | sudo bash
```

非交互安装：

```bash
curl -fsSL https://raw.githubusercontent.com/Atticus6/xhttp-node/main/install.sh | \
  sudo bash -s -- \
  --master node.example.com:9091 \
  --id n_xxx \
  --key '<通讯密钥>'
```

安装脚本会：

- 检测 CPU 架构（amd64 / arm64 / armv7 / 386 / riscv64 / loong64）
- 从 GitHub Release 下载静态二进制
- 校验 SHA256SUMS
- 创建 `xhttp-node` 系统用户
- 写入 `/etc/xhttp-node/node.env`（0600/0640）
- 裸机默认尝试开启 BBR（可用 `--no-bbr` 关闭）
- 安装并启动 systemd 或 OpenRC 服务（Alpine 使用 OpenRC）

安装后：

```bash
systemctl status xhttp-node
journalctl -u xhttp-node -f
```

如果使用镜像或自建 Release，可设置：

```bash
XHTTP_NODE_BASE_URL=https://mirror.example.com/xhttp-node/releases/download/v0.1.0
```

脚本会从该地址下载 `xhttp-node_linux_<arch>.tar.gz` 和 `SHA256SUMS`。

### 纯 Linux 直接 HTTPS

如果 80/443 对公网开放，且域名的 A/AAAA 记录直接指向本机，可以设置 `SSL_DOMAIN` 让节点自动申请证书并直接提供 HTTPS：

```bash
curl -fsSL https://raw.githubusercontent.com/Atticus6/xhttp-node/main/install.sh | \
  sudo bash -s -- \
  --master node.example.com:9091 \
  --id n_xxx \
  --key '<通讯密钥>' \
  --ssl-domain node2.example.com \
  --acme-email you@example.com
```

或者使用环境变量：

```bash
curl -fsSL ... | sudo SSL_DOMAIN=node2.example.com ACME_EMAIL=you@example.com \
  bash -s -- --master ...
```

要求：

- `SSL_DOMAIN` 的 DNS 直接指向本机，80/443 没有被其他程序占用
- 域名不要开启 Cloudflare 代理（橙云），否则 HTTP-01 验证可能失败
- 首次启动会自动申请证书，缓存在 `/var/lib/xhttp-node/acme`
- 申请失败会在客户端握手时重试；查看日志确认原因

证书申请使用 Let's Encrypt HTTP-01，不依赖 certbot。需要测试环境时可设置 `NODE_ACME_DIRECTORY=https://acme-staging-v02.api.letsencrypt.org/directory`。

### BBR

安装脚本在裸机（非容器）上默认尝试开启 BBR：

```bash
sysctl net.ipv4.tcp_congestion_control
```

如果内核不支持 BBR，会打印警告并跳过，不影响节点启动。可以显式控制：

```bash
... | sudo bash -s -- --bbr
... | sudo bash -s -- --no-bbr
```

对应环境变量为 `XHTTP_NODE_BBR=auto|1|0`。

## Docker 部署

```bash
cp .env.example .env
vi .env

docker compose up -d
docker compose logs -f
```

或直接运行：

```bash
docker run -d \
  --name xhttp-node \
  --restart unless-stopped \
  -e NODE_MASTER=node.example.com:9091 \
  -e NODE_ID=n_xxx \
  -e NODE_KEY='<通讯密钥>' \
  ghcr.io/atticus6/xhttp-node:latest
```

不需要映射端口；容器使用非 root 用户、只读根文件系统并丢弃全部 capabilities。完整说明见 [docs/DOCKER.md](docs/DOCKER.md)。

## 配置

配置文件：`/etc/xhttp-node/node.env`

```bash
NODE_MASTER=node.example.com:9091
NODE_ID=n_xxx
NODE_NAME=hk-1
NODE_KEY=<32字节Base64通讯密钥>
NODE_ALLOW_PRIVATE=false
NODE_MAX_SESSIONS=256
```

| 变量 | 说明 |
| --- | --- |
| `NODE_MASTER` | 主节点 TCP 地址，必须是 `IP:PORT` 或 `host:port` |
| `NODE_ID` | 主节点后台创建的节点 ID |
| `NODE_NAME` | 节点名称，默认主机名 |
| `NODE_KEY` | 32 字节通讯密钥，Base64 或 URL-safe Base64 |
| `NODE_KEY_FILE` | 从文件读取通讯密钥，设置后优先于 `NODE_KEY` |
| `NODE_ALLOW_PRIVATE` | 是否允许访问内网/回环目标，默认 `false` |
| `NODE_MAX_SESSIONS` | 最大并发会话数，默认 256 |
| `NODE_XHTTP_ENABLED` | 是否启用独立 XHTTP + VLESS 入口 |
| `NODE_XHTTP_LISTEN` | 监听地址，默认 `:8080`；设置 `SSL_DOMAIN` 后仍保留该明文入口 |
| `NODE_XHTTP_PATH` | XHTTP 路径，默认 `/xhttp` |
| `NODE_PUBLIC_PORT` | 订阅返回端口，默认 `443` |
| `NODE_XHTTP_TLS` | 订阅是否标记 TLS，默认 `true` |
| `NODE_USAGE_INTERVAL` | 用量上报间隔，默认 `1h` |
| `NODE_XHTTP_UUIDS` | 静态 UUID 列表，主节点 AUTH 会覆盖 |
| `PUBLIC_HOSTS` | 容器公网域名；不填则自动检测 PaaS 变量 |
| `SSL_DOMAIN` | 纯 Linux 直接 HTTPS 的域名；设置后自动监听 80/443 并申请证书，同时保留 `NODE_XHTTP_LISTEN`（`:8080`）明文入口 |
| `ACME_EMAIL` | ACME 账户邮箱，可选 |
| `NODE_ACME_CACHE` | 证书缓存目录，默认 `/var/lib/xhttp-node/acme` |
| `NODE_ACME_DIRECTORY` | ACME 目录 URL，默认 Let's Encrypt 生产环境 |
| `NODE_HTTP_LISTEN` | ACME HTTP-01 监听地址，默认 `:80` |
| `NODE_HTTPS_LISTEN` | HTTPS 监听地址，默认 `:443` |
| `NODE_TG_SECRET` | Telegram Web Proxy 密钥，32 位 hex 或 dd/ee/ef 开头的 34 位 hex；配置后在 HTTP/HTTPS 监听上启用 |

修改配置后：

```bash
sudo systemctl restart xhttp-node
```

也可以手动运行：

```bash
export NODE_MASTER=node.example.com:9091
export NODE_ID=n_xxx
export NODE_NAME=hk-1
export NODE_KEY='<通讯密钥>'
xhttp-node
```

## Telegram Web Proxy

设置 `NODE_TG_SECRET` 后，节点会在现有 HTTP/HTTPS 监听上同时提供 Telegram Web Proxy（MTProto over WebSocket）：

```bash
NODE_TG_SECRET=dd00112233445566778899aabbccddeeff
```

- 需要启用 XHTTP/HTTPS 监听（例如设置 `SSL_DOMAIN` 或 `NODE_XHTTP_ENABLED=true`），并且客户端通过 HTTPS/WSS 访问该域名
- 提供与参考实现一致的接口：`GET /?bridge=<签名>`、`POST/DELETE /api/v1/session`、`GET /api/v1/ws`
- 服务端会把 MTProto 流连接到 `kws*.web.telegram.org/apiws`
- Telegram 客户端分享链接：`https://t.me/webproxy?server=<域名>&secret=<NODE_TG_SECRET>`

## 为什么不用 WebSocket

NodeLink 直接使用 TCP：

```text
主节点 node.example.com:9091  <-- TCP + Noise -->  子节点
```

没有 HTTP Upgrade、WebSocket 分帧、TLS 外层或反向代理。  
数据帧由长度前缀 + Noise AEAD 加密组成，路径更短、内存更少、吞吐更高。

代价是需要主节点开放一个 TCP 端口（默认 9091），并绑定固定公网 IP，保证 5 个公网 IP 场景下回包源地址稳定。

## 支持平台

Release 提供 Linux 静态二进制：

- `linux/amd64`
- `linux/arm64`
- `linux/armv7`
- `linux/386`
- `linux/riscv64`
- `linux/loong64`

常见发行版：Debian、Ubuntu、CentOS、Rocky、AlmaLinux、Fedora、Alpine、Arch、openSUSE、OpenWrt 等。  
systemd 发行版会自动安装 systemd 服务；Alpine/OpenRC 会自动安装 OpenRC 服务；其他非 systemd 环境只安装二进制和配置，并给出手动运行命令。

## 协议

- 传输：TCP
- 握手：Noise `NNpsk0`（X25519 + ChaCha20-Poly1305）
- 密钥：每个节点一个 32 字节通讯密钥
- 帧：4 字节长度前缀 + 16 字节头 + payload
- 多路复用：一条 TCP 连接承载多个 session
- 心跳：20 秒 PING，60 秒无响应判定离线
- 支持 TCP 目标转发，UDP 按数据报帧转发

详细协议见 [docs/PROTOCOL.md](docs/PROTOCOL.md)。

## 安全

- 默认拒绝回环、内网、链路本地、组播目标，避免被当作内网跳板
- 需要访问子节点内网时显式设置 `NODE_ALLOW_PRIVATE=true`
- 通讯密钥只保存在主节点后台和子节点本地配置
- 丢失密钥时在主节点轮换，旧连接立即失效
- 子节点默认不需要 root，systemd 使用独立的 `xhttp-node` 用户；启用 `SSL_DOMAIN` 时通过 `CAP_NET_BIND_SERVICE` 监听 80/443

## 手动构建

```bash
go build -trimpath -ldflags "-s -w" -o xhttp-node ./cmd/xhttp-node
go test ./...
```

交叉编译示例：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o xhttp-node ./cmd/xhttp-node
```

## Release

推送 `v*` tag 会触发 GitHub Actions：

```bash
git tag v0.1.0
git push origin v0.1.0
```

Actions 会自动构建全部 Linux 架构、生成 `SHA256SUMS` 并发布 Release。

本地打包：

```bash
./scripts/build-release.sh v0.1.0
```

产物在 `dist/`。

## 目录

```text
cmd/xhttp-node/       程序入口
internal/link/        NodeLink 协议、Noise、帧、Agent
install.sh            Linux 一键安装
Dockerfile            Docker 镜像
docker-compose.yml    Docker Compose
.env.example          Docker/环境变量模板
packaging/            systemd 单元示例
.github/workflows/    CI 与 Release
docs/PROTOCOL.md      协议说明
```

## 许可证

MIT

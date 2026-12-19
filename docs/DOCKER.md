# Docker 部署

`xhttp-node` 支持 Docker / Docker Compose 部署，镜像内只包含静态二进制和运行用户，不需要在容器内安装 Go、WireGuard 或系统依赖。

## 1. 使用 GHCR 镜像

发布后镜像地址：

```text
ghcr.io/atticus6/xhttp-node:latest
```

拉取并运行：

```bash
docker run -d \
  --name xhttp-node \
  --restart unless-stopped \
  -e NODE_MASTER=node.example.com:9091 \
  -e NODE_ID=n_xxx \
  -e NODE_NAME=hk-1 \
  -e NODE_KEY='<通讯密钥>' \
  ghcr.io/atticus6/xhttp-node:latest
```

只使用 NodeLink 时不需要映射端口；启用 `NODE_XHTTP_ENABLED=true` 时，容器内监听 8080，Docker 需要映射：

```yaml
ports:
  - "8080:8080"
```

PaaS 环境通常不需要手动映射，由平台将 443 转发到容器 8080。

`SSL_DOMAIN` 直接申请证书主要用于裸机安装。容器默认使用非 root 用户，不能直接监听 80/443；如果要在容器内启用，需要映射端口并使用 root/`NET_BIND_SERVICE`，或者继续由 PaaS/反向代理终止 TLS。BBR 是宿主机内核参数，容器内安装脚本会跳过。

## 2. Docker Compose

复制环境变量模板：

```bash
cp .env.example .env
vi .env
```

编辑：

```bash
NODE_MASTER=node.example.com:9091
NODE_ID=n_xxx
NODE_NAME=hk-1
NODE_KEY=<通讯密钥>
NODE_ALLOW_PRIVATE=false
NODE_MAX_SESSIONS=256
```

启动：

```bash
docker compose up -d
docker compose logs -f
```

停止：

```bash
docker compose down
```

## 3. 环境变量

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `NODE_MASTER` | 是 | 主节点 TCP 地址，例如 `node.example.com:9091` |
| `NODE_ID` | 是 | 主节点后台创建的节点 ID |
| `NODE_NAME` | 否 | 节点名称，默认主机名 |
| `NODE_KEY` | 是* | 32 字节通讯密钥，Base64 / URL-safe Base64 |
| `NODE_KEY_FILE` | 否* | 从文件读取通讯密钥；设置后优先于 `NODE_KEY` |
| `NODE_ALLOW_PRIVATE` | 否 | 是否允许访问内网/回环目标，默认 `false` |
| `NODE_MAX_SESSIONS` | 否 | 最大并发会话数，默认 `256` |
| `NODE_XHTTP_ENABLED` | 否 | 启用独立 XHTTP + VLESS 服务，默认 `false` |
| `NODE_XHTTP_LISTEN` | 否 | 监听地址，默认 `:8080`；设置 `SSL_DOMAIN` 后仍保留该明文入口 |
| `NODE_XHTTP_PATH` | 否 | XHTTP 路径，默认 `/xhttp` |
| `NODE_PUBLIC_PORT` | 否 | 订阅返回端口，默认 `443` |
| `NODE_XHTTP_TLS` | 否 | 订阅标记 TLS，默认 `true` |
| `NODE_USAGE_INTERVAL` | 否 | 用量上报间隔，默认 `1h` |
| `NODE_XHTTP_UUIDS` | 否 | 静态用户 UUID 列表；主节点会通过 AUTH 同步覆盖 |
| `PUBLIC_HOSTS` | 否 | 容器公网域名；未设置时自动读取 PaaS 变量 |
| `SSL_DOMAIN` | 否 | 纯 Linux 直接 HTTPS 域名；设置后监听 80/443 并自动申请证书，同时保留 `NODE_XHTTP_LISTEN`（`:8080`）明文入口 |
| `ACME_EMAIL` | 否 | ACME 账户邮箱，可选 |
| `NODE_ACME_CACHE` | 否 | 证书缓存目录，默认 `/var/lib/xhttp-node/acme` |
| `NODE_ACME_DIRECTORY` | 否 | ACME 目录 URL，默认 Let's Encrypt 生产环境 |
| `NODE_HTTP_LISTEN` | 否 | ACME HTTP-01 监听地址，默认 `:80` |
| `NODE_HTTPS_LISTEN` | 否 | HTTPS 监听地址，默认 `:443` |

\* `NODE_KEY` 与 `NODE_KEY_FILE` 至少设置一个。

## 4. 使用 Docker Secret

更推荐把通讯密钥放在 Docker secret 中：

```yaml
services:
  xhttp-node:
    image: ghcr.io/atticus6/xhttp-node:latest
    restart: unless-stopped
    environment:
      NODE_MASTER: node.example.com:9091
      NODE_ID: n_xxx
      NODE_NAME: hk-1
      NODE_KEY_FILE: /run/secrets/node_key
    secrets:
      - node_key

secrets:
  node_key:
    file: ./node.key
```

`node.key` 只包含通讯密钥，文件权限建议 `600`。

## 5. 构建镜像

本地：

```bash
docker build -t xhttp-node:dev .
docker run --rm xhttp-node:dev -version
```

多架构构建：

```bash
docker buildx build \
  --platform linux/amd64,linux/arm64,linux/arm/v7 \
  -t ghcr.io/atticus6/xhttp-node:dev \
  .
```

## 6. 更新

```bash
docker compose pull
docker compose up -d
```

## 7. 查看状态

```bash
docker compose ps
docker compose logs --tail=100
docker inspect xhttp-node --format '{{.State.Status}}'
```

容器使用非 root 用户运行，根文件系统只读，并丢弃全部 Linux capabilities。

## 8. 注意

- 容器不需要暴露任何端口。
- 如果需要访问子节点所在主机的内网，设置 `NODE_ALLOW_PRIVATE=true` 并按需增加目标限制。
- 容器重启不会丢失任何状态；Agent 本身无状态。
- 主节点 `xhttp-server` 已支持 NodeLink 服务端（`9091/TCP` + Noise）。

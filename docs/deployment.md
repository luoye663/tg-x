# 部署与维护

[返回首页](../README.md) · [首次设置](usage.md) · [版本发布](release.md)

## 使用已有镜像

将 [compose.yaml](../compose.yaml) 和 [.env.example](../.env.example) 放在同一目录。按需复制 `.env.example` 为 `.env`，然后运行以下命令。

```sh
docker compose up -d
docker compose logs tg-x
```

默认使用 `ghcr.io/luoye663/tg-x:latest`。固定版本时，在 `.env` 中设置 `TGX_IMAGE=ghcr.io/luoye663/tg-x:v1.0.0`。试用 RC 时将标签改为实际发布的版本，如 `v1.1.0-rc.1`。

远程 NAS 可以使用 `ssh -L 8080:127.0.0.1:8080 user@nas` 转发端口，再访问本机控制台。如需调整目录、端口或监听地址，复制 `.env.example` 为 `.env` 并修改对应值，再运行 `docker compose up -d`。通过 HTTPS 反向代理使用时设置 `TGX_SECURE=1`，保留原始 Host，关闭 `/api/v1/events` 的响应缓冲，并允许所需的文件上传大小。

| 配置 | 默认值 | 用途 |
| --- | --- | --- |
| TGX_IMAGE | ghcr.io/luoye663/tg-x:latest | 镜像名称和标签 |
| TGX_DATA_DIR | ./data | 挂载到 /data，保存 SQLite、Telegram 会话、机器人凭证和任务 |
| TGX_DOWNLOAD_DIR | ./downloads | 挂载到 /downloads，管理员可读写此目录中的所有普通文件 |
| TGX_BIND / TGX_PORT | 127.0.0.1 / 8080 | 宿主机监听地址和端口 |
| TGX_UID / TGX_GID | 0 / 0 | 容器运行身份。可指定拥有两个挂载目录读写权限的非特权用户 |
| TGX_SETUP_KEY | 自动生成 | 仅创建第一个管理员时使用 |
| TGX_SECURE | 0 | 设为 1 后，浏览器只在 HTTPS 下发送登录 Cookie |
| TGX_IPV6 | true | 在项目默认 Docker 网络开启 IPv4 / IPv6 双栈。仅用 IPv4 时可设为 false |

数据目录与存储目录必须相互独立。数据目录应放在支持 SQLite WAL 的本地文件系统上，限制为服务账号访问。备份前先停止服务，一起保存数据目录和下载目录。一个数据目录只运行一个实例，绑定一个机器人身份。

## 容器 IPv6

Compose 默认启用双栈，由 Docker 为项目网络分配 IPv6 子网。管理员页面仍默认只发布到宿主机 `127.0.0.1:8080`。应用内部使用 IPv4 回环代理，不影响连接 IPv6 节点。

1. 在运行 Docker Engine 的 Linux 主机上检查 IPv6 地址和路由。公网 IPv6 需要上游提供可用地址和路由；只有 `::1`、`fe80::` 或容器私有地址时，启用 Docker 双栈不能单独解决公网连接问题。

   ```sh
   ip -6 addr show scope global
   ip -6 route show default
   ip -6 route get 2606:4700:4700::1111
   ```

2. 使用新版 Docker Engine 和 Compose 插件。在 `.env` 中设置 `TGX_IPV6=true`。已存在的 IPv4 网络需要重建。先确认任务已结束、挂载目录和镜像选择正确，再执行以下命令。使用本地镜像的部署需设置 `TGX_IMAGE=tg-x:local`，或在以下每条命令中使用 `docker compose -f compose.yaml -f compose.build.yaml`。`down` 会短暂停服并移除项目网络，保留挂载的数据库和下载目录。

   ```sh
   docker compose config --quiet
   docker compose down
   docker compose up -d
   docker compose ps
   ```

3. 检查网络、容器 IPv6 地址和路由。镜像内可以直接读取 `/proc`，无需安装 `ip`。

   ```sh
   cid=$(docker compose ps -q tg-x)
   docker inspect -f '{{range $name, $net := .NetworkSettings.Networks}}{{$name}} IPv6={{$net.GlobalIPv6Address}} gateway={{$net.IPv6Gateway}}{{end}}' "$cid"
   docker compose exec tg-x cat /proc/net/if_inet6
   docker compose exec tg-x cat /proc/net/ipv6_route
   ```

容器应有 `eth0` 的 IPv6 地址和默认网关。若宿主机可用而容器无法出网，检查 Docker 的 IPv6 地址池、系统 IPv6 转发和防火墙的转发、回程及 NAT 规则。项目使用独立的 Compose bridge，无需开放管理端口或给容器特权。需回到 IPv4 时设置 `TGX_IPV6=false`，再按步骤 2 重建网络。

### WSL2 宿主机

先在 Windows PowerShell 用 `Get-NetRoute -AddressFamily IPv6 -DestinationPrefix ::/0` 检查上游路由。若 Windows 有 IPv6 而 WSL2 没有，在支持镜像网络的 Windows 11 22H2 或更新版本上更新 WSL（`wsl --update`），将以下配置合并到 `%UserProfile%\.wslconfig` 的 `[wsl2]` 段：

```ini
[wsl2]
networkingMode=mirrored
```

保存工作后执行 `wsl --shutdown`（会停止所有 WSL 实例），重新启动发行版及 Docker，再按步骤 1 检查实际运行 Docker 的环境。若 Windows 自身没有 IPv6 默认路由，需先配置路由器、运营商或其他可用 IPv6 上游。恢复原网络模式时撤销该配置并再次重启 WSL。

## 从源码构建

在仓库根目录执行以下命令。构建配置复用默认的端口和挂载目录，生成本地镜像 `tg-x:local`。

```sh
docker compose -f compose.yaml -f compose.build.yaml up -d --build
```

单独打包可执行 `make image`。使用本地镜像启动时，在 `.env` 中设置 `TGX_IMAGE=tg-x:local`。

## 离线部署

从同一个 [Release](https://github.com/luoye663/tg-x/releases) 下载镜像压缩包、`compose.yaml`、`.env.example` 和 `SHA256SUMS`，复制到目标主机的同一目录。若下载的配置示例名为 `env.example`，先将它改名为 `.env.example` 再校验。将示例版本替换为下载的版本。

```sh
sha256sum -c SHA256SUMS
docker load -i tg-x-v1.0.0-linux-amd64.tar.gz
```

在 `.env` 中设置 `TGX_IMAGE=ghcr.io/luoye663/tg-x:v1.0.0`，运行 `docker compose up -d --pull never`。RC 使用完整的 RC 标签。

## 备份、升级与回滚

确认无正在传输的任务，停止服务并完整备份数据目录和下载目录。备份需包含 SQLite 数据库、X 密钥 `x.key` 和独立的远程存储密钥 `storage.key`（如已生成）。远端文件请在各自的存储端备份。

使用预构建镜像时，按需调整 `.env` 的标签，执行 `docker compose pull` 和 `docker compose up -d`。源码部署重复上方构建命令。

服务启动时自动迁移本地存储 ID、任务关联和回收站，旧任务继续使用原有保存路径，已有文件不会被重新整理。升级重启后网页管理员需重新登录。

回滚时停止服务，保留当前数据副本，恢复升级前的备份，将 `TGX_IMAGE` 指向对应旧版本后重新启动。

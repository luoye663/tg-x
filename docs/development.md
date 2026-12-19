# 本地开发与测试

[返回首页](../README.md) · [部署](deployment.md) · [版本发布](release.md)

根目录的 `main.go` 嵌入前端资源并启动服务。Go 业务代码按职责放在 `internal/` 下，测试文件与对应包放在一起。

| 包 | 职责 |
| --- | --- |
| `app` | HTTP 接口、机器人交互、任务调度、存储操作和持久化 |
| `config` | 用户授权、偏好继承和存储配置校验 |
| `fileutil` | 路径校验、文件名清理和 UTF-8 文本截断 |
| `transfer` | 传输条目、Telegram 附件解析、流式下载和断点续传 |
| `webmedia` | 网页媒体提取、动态解析和分片下载 |
| `xmedia` | X 帖子链接校验、媒体解析和代理请求 |

## 开发环境

使用 Linux AMD64、Go 1.26 或更高版本、GCC、Node.js 24 和 npm。使用远程存储需将 Rclone 1.73.2 放入服务 PATH。X 下载还需要安装 FFmpeg，并在 Python 虚拟环境中安装 `requirements.txt` 的命令行工具，确保 python3、gallery-dl 和 yt-dlp 在同一个虚拟环境及服务进程 PATH 中。

```sh
make ui
make run
```

直接运行时可通过 `TGX_ADDR`、`TGX_DATA`、`TGX_ROOT` 指定监听地址、数据目录和下载根目录。默认值为 `127.0.0.1:8080`、`data` 和 `downloads`。另开终端运行 `make dev`，Vite 将 `/api` 代理到本机 8080 端口。后续运行 `make run` 直接使用现有前端资源。

执行 `make build` 生成内嵌前端的 `./tg-x`，执行 `make image` 构建 `tg-x:local`。默认版本为 `dev`，可用 `make build VERSION=v1.0.0-rc.1` 验证版本展示。执行 `make help` 查看全部命令。

## 测试

```sh
make build
make vet
make test
(cd web && npx playwright install chromium)
make e2e
```

浏览器测试会启动独立服务并使用临时目录。需要联网验证 X 混合帖时，在项目根目录执行 `TGX_LIVE_X=1 go test -count=1 -run TestLiveMixedPost -v ./internal/app`。在 web 目录执行 `TGX_LIVE_X=1 npm test` 可额外验证浏览器中的真实 X 下载和重复处理。常规测试使用模拟 Telegram RPC 验证大文件续传，真实机器人验收需要配置自己的凭证并从白名单账号发起私聊。

安装 Rclone 后，可用 `TGX_STREAM_TEST=1 go test -race -run TestLargeWebDAVStream -count=1 -v ./internal/app` 测试 512 MiB 流式中转。测试会在本机启动独立的临时 WebDAV 服务。使用 `TGX_PROXY_TEST=1 go test -run TestXProxyRouting -count=1 -v ./internal/app` 还会检查 gallery-dl 和 yt-dlp 的实际代理连接。

Docker 镜像包含网页解析依赖。手动部署时，确保 `python3 -I -m yt_dlp --version` 能读取 `requirements.txt` 中的版本，并将 `ffmpeg`、`chromium` 放入服务 PATH。缺少 Chromium 时仍可使用轻量解析。安装 Rclone 后运行 `TGX_WEB_TEST=1 go test -race -count=1 ./internal/webmedia ./internal/app`，使用本地测试网页验证动态回退、HLS、DASH、预览和 WebDAV 发布。

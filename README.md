# TG-X

[![CI](https://github.com/luoye663/tg-x/actions/workflows/ci.yml/badge.svg)](https://github.com/luoye663/tg-x/actions/workflows/ci.yml)
[GitHub Releases](https://github.com/luoye663/tg-x/releases) · [容器镜像](https://github.com/luoye663/tg-x/pkgs/container/tg-x)

将 Telegram 私聊中的文件、相册、X 帖子和公开网页媒体保存到本地磁盘、SMB、WebDAV 或 FTP / FTPS。

- 在 Telegram 中选择存储位置、画质和命名规则，查看下载进度。
- 在 Web 控制台管理用户授权、下载任务、文件和回收站。
- 支持相册分组、重复文件处理、失败重试和任务恢复。

## 快速部署

在 Linux AMD64 主机或 NAS 上安装 Docker 和 Compose，下载 [compose.yaml](compose.yaml)，在文件所在目录运行以下命令。

```sh
docker compose up -d
docker compose logs tg-x
```

1. 打开 [管理控制台](http://127.0.0.1:8080)，使用日志中的初始化密钥创建管理员密码。已配置 `TGX_SETUP_KEY` 时使用该值。
2. 从 [my.telegram.org](https://my.telegram.org) 获取 API ID 和 API Hash，从 [@BotFather](https://t.me/BotFather) 获取 Bot Token，在「系统设置」中保存。
3. 在「存储管理」添加目录。使用 `.` 对应宿主机的 `./downloads`。
4. 私聊机器人发送 `/start` 获取数字 ID，在「用户管理」添加该 ID 并授权目录，即可发送文件或链接。

默认仅监听本机 8080 端口。远程访问、目录映射和离线安装见[部署指南](docs/deployment.md)。

## 更新

控制台左下角显示当前版本和最新稳定版。默认镜像 `latest` 跟随正式发布。完成[备份](docs/deployment.md)后运行以下命令。

```sh
docker compose pull
docker compose up -d
```

## 文档

| 指南 | 内容 |
| --- | --- |
| [部署与维护](docs/deployment.md) | 环境变量、反向代理、源码构建、离线部署和回滚 |
| [使用指南](docs/usage.md) | 首次设置、机器人命令、任务调度与恢复 |
| [存储管理](docs/storage.md) | 远程存储、文件管理和回收站 |
| [媒体下载](docs/media.md) | 网页解析、画质选择与 X 账号 |
| [归档规则](docs/archive.md) | 分组、文件命名和重复处理 |
| [本地开发](docs/development.md) | 项目结构、运行、构建和测试 |
| [版本发布](docs/release.md) | CI、正式版和 RC 发布 |

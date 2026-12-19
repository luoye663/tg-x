# 版本发布

[返回首页](../README.md) · [部署与回滚](deployment.md) · [本地开发](development.md)

## 持续集成

向 main 提交、合并或发起 PR 时，[CI](https://github.com/luoye663/tg-x/actions/workflows/ci.yml) 检查 Compose、文档链接、前后端构建、静态分析、Go 竞态测试、Playwright 和镜像启动。浏览器测试失败后可从运行页面下载测试结果。

## 手动发布

1. 打开 [Release 工作流](https://github.com/luoye663/tg-x/actions/workflows/release.yml)，点击 **Run workflow**，选择 main。
2. 输入完整版本号。正式版使用递增的 `vX.Y.Z`，候选版使用 `vX.Y.Z-rc.N`。
3. 工作流对选定提交执行 CI，构建 Linux AMD64 镜像，登录临时容器检查当前版本，然后推送 GHCR 镜像、创建 Git 标签并上传附件。
4. 在 [Releases](https://github.com/luoye663/tg-x/releases) 检查发布说明和附件。首次发布后，在 GHCR 软件包设置中确认可见性为 Public，验证未登录用户可以拉取镜像。

| 版本示例 | GitHub Release | GHCR 标签 |
| --- | --- | --- |
| `v1.0.0` | 正式版，标为 Latest | `v1.0.0`、`latest` |
| `v1.1.0-rc.1` | 公开的 Pre-release | `v1.1.0-rc.1` |

两类版本均提供 `tg-x-<版本>-linux-amd64.tar.gz`、`compose.yaml`、`.env.example` 和 `SHA256SUMS`。使用方法见[离线部署](deployment.md)。

发布任务使用仓库的 `GITHUB_TOKEN`，需要写入仓库内容和软件包的权限。发布中断后，从原运行页面重新运行失败任务，复用同一提交的标签、镜像和发布草稿。若同名标签或镜像已指向其他提交，请使用新版本号。

## 控制台版本检查

服务端从 GitHub Releases 选取版本号最高的正式版，排除草稿和预发布。成功结果缓存 6 小时，请求失败后保留上次结果，15 分钟后可重试。运行 RC 时，只有更高的正式版会触发更新提示。

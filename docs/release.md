# 版本发布

[返回首页](../README.md) · [部署与回滚](deployment.md) · [本地开发](development.md)

## 持续集成

向 main 推送或提交 PR 时，[CI](https://github.com/luoye663/tg-x/actions/workflows/ci.yml) 先检查 Compose、文档链接、脚本语法和任务选择规则，再并行运行相关任务。

| 变更 | 后端静态检查与竞态测试 | 前端构建、Go 编译与 Playwright | 镜像构建与启动 |
| --- | --- | --- | --- |
| 仅文档 | — | — | — |
| Go 代码 | ✓ | ✓ | — |
| 前端源码、静态资源或浏览器测试 | — | ✓ | — |
| 依赖、构建配置、工作流等 | ✓ | ✓ | ✓ |

同一分支或 PR 的新提交会取消上一轮普通 CI。main 从上次检查成功的提交开始比较，PR 比较合并结果与目标分支。首次推送或无法确定变更范围时执行全部检查。浏览器测试失败后可从运行页面下载测试结果。

## 手动发布

1. 打开 [Release 工作流](https://github.com/luoye663/tg-x/actions/workflows/release.yml)，点击 **Run workflow**，选择 main。
2. 输入完整版本号。正式版使用递增的 `vX.Y.Z`，候选版使用 `vX.Y.Z-rc.N`。Actions 运行列表会显示输入的版本号，例如 `Release v1.1.0-rc.1`。
3. 工作流核对选定提交的测试结果，构建 Linux AMD64 镜像，登录临时容器检查当前版本，然后推送 GHCR 镜像、创建 Git 标签并上传附件。
4. 在 [Releases](https://github.com/luoye663/tg-x/releases) 检查发布说明和附件。首次发布后，在 GHCR 软件包设置中确认可见性为 Public，验证未登录用户可以拉取镜像。

发布会查询同一提交最近一次 main 推送的 CI，最多等待 10 分钟。仅当整次运行成功，且基础检查、后端和集成测试全部通过时，才复用结果。检查缺失、失败、超时或查询异常时自动补跑。每次发布都会启动目标镜像并核对版本号。

| 版本示例 | GitHub Release | GHCR 标签 |
| --- | --- | --- |
| `v1.0.0` | 正式版，标为 Latest | `v1.0.0`、`latest` |
| `v1.1.0-rc.1` | 公开的 Pre-release | `v1.1.0-rc.1` |

两类版本均提供 `tg-x-<版本>-linux-amd64.tar.gz`、`compose.yaml`、`.env.example` 和 `SHA256SUMS`。使用方法见[离线部署](deployment.md)。

发布任务使用仓库的 `GITHUB_TOKEN`，需要写入仓库内容和软件包的权限。发布中断后，从原运行页面重新运行失败任务，复用同一提交的标签、镜像和发布草稿。若同名标签或镜像已指向其他提交，请使用新版本号。

## 控制台版本检查

服务端从 GitHub Releases 选取版本号最高的正式版，排除草稿和预发布。成功结果缓存 6 小时，请求失败后保留上次结果，15 分钟后可重试。运行 RC 时，只有更高的正式版会触发更新提示。

# 袖蝶 Helico

袖蝶 Helico 是用 Wails 3 和 Go 构建的桌面工作台，用于管理 Agent 会话、任务、项目和自动化。Go 承担后台运行、数据存储和原生插件，安装包内的 Node.js、npm 和 npx 专供 Node MCP 使用。

首个发行版本为 `v1.0.0-beta`，提供 Windows、Linux 和 macOS 安装包。[下载桌面测试版](https://github.com/run-bigpig/helico/releases/tag/v1.0.0-beta)

安装后可在应用的「帮助」中打开使用指南。[中文指南](docs/GETTING-STARTED.md) · [English guide](docs/GETTING-STARTED.en.md)

桌面安装包见 [发行列表](https://github.com/run-bigpig/helico/releases)。插件源码、SDK 和新安装包位于 [Helico 插件仓库](https://github.com/run-bigpig/helico-plugins)。宠物目录、社区资源包和创作工具位于 [Helico 宠物仓库](https://github.com/run-bigpig/helico-pets)。[中文创作指南](https://github.com/run-bigpig/helico-pets/blob/main/docs/branding/pets/creating-your-pet.md) · [Pet creation guide](https://github.com/run-bigpig/helico-pets/blob/main/docs/branding/pets/creating-your-pet.en.md) · [Go 插件发行列表](https://github.com/run-bigpig/helico-plugins/releases) · [袖蝶宠物目录](https://github.com/run-bigpig/helico-pets/blob/main/catalog-v2.json) · [反馈问题](https://github.com/run-bigpig/helico/issues/new)

## 发布桌面应用

推送 `vX.Y.Z` 或 `vX.Y.Z-beta.N` 标签后，GitHub Actions 会构建 Windows x64 安装程序、Linux x64 DEB 与 AppImage、macOS x64 与 arm64 DMG，再将安装包和 `SHA256SUMS` 发布到同一标签。带预发布后缀的标签会创建预发行版。手动运行工作流可以验证构建。

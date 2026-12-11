<div align="center">

<img src="docs/assets/readme/icon.webp" width="88" alt="袖蝶 Helico 图标">

# 袖蝶 Helico

**在一个工作台里，和不同的 Agent 一起做项目。**

桌面 Agent 工作台<br>
会话与移交 · 任务看板 · Git 工作树 · 定时运行 · 工作项集成

![Wails 3](https://img.shields.io/badge/Wails-3-DF0000?logo=wails&logoColor=white)
![Go](https://img.shields.io/badge/Go-1.26-007D9C?logo=go&logoColor=white)
![React](https://img.shields.io/badge/React-19-087EA4?logo=react&logoColor=white)

[下载正式版 v1.0.0](https://github.com/run-bigpig/helico/releases/tag/v1.0.0) · [下载 v1.0.1-beta.1](https://github.com/run-bigpig/helico/releases/tag/v1.0.1-beta.1) · [快速开始](#快速开始) · [使用指南](docs/GETTING-STARTED.md) · [English guide](docs/GETTING-STARTED.en.md)

<img src="docs/assets/readme/overview.webp" width="1040" alt="袖蝶总览，左侧显示按项目整理的 Agent 会话，右侧显示待办和接下来的运行安排">

<sub>界面截图来自 Windows 上的 Helico，使用演示项目和示例数据。</sub>

</div>

---

## 一个项目，几条工作线

和 Codex 确认搜索交互，让 Claude Code 接着写测试，再约一个时间回顾当天的改动。回到袖蝶时，从「总览」就能看到哪些事需要你确认、哪些工作正在跑、接下来有什么安排。

Helico 接入 Codex、Claude Code、OpenCode 等 Agent。会话、任务和项目目录集中在桌面端，文件、Git、终端和浏览器也可以在同一个窗口里打开。

## 快速开始

从 [正式版发行页](https://github.com/run-bigpig/helico/releases/tag/v1.0.0) 下载适合你系统的安装包。发行页提供 `SHA256SUMS`，可用于校验下载。

| 系统 | 安装包 |
| --- | --- |
| Windows x64 | `.exe` 安装程序 |
| Linux x64 | `.deb` 或 `.AppImage` |
| macOS | Apple 芯片选 `arm64.dmg`，Intel 芯片选 `x64.dmg` |

1. 启动袖蝶，按首次引导检查 Agent。在 **设置 → Agent** 可以查看安装和登录状态，也能打开安装或登录入口。
2. 用 Agent 自己的账号登录，或在 **设置 → 账号与服务商** 添加兼容的模型服务商。
3. 点侧栏 **会话** 旁的 **＋**，选择 Agent 和项目目录，发送第一条消息。想先把工作整理成卡片，可以从 **任务 → 新建任务** 开始。

应用内可从 **帮助 → 使用指南** 查阅配置步骤。安装包自带供 Node MCP 使用的 Node.js、npm 和 npx。原生插件可从 **设置 → 插件** 在线安装。

---

## 会话可以接着聊，任务可以交给 Agent

把同一项目的会话放在一起，重要的对话可以置顶，两条会话也可以分屏并排。需要换 Agent 时，可以把聊天记录和补充说明一起移交，在原项目目录继续工作。启用会话读取权限后，还能在输入框里用 `@` 引用其他会话。

把需求写成任务，选好仓库和 Agent，再从任务卡片启动。看板按「未执行」「执行中」「待验收」「已完成」组织工作，任务之间可以设置依赖。启动时可为任务选择起始分支和 Git 工作树，在工作台里查看改动和提交。

<p align="center"><img src="docs/assets/readme/tasks.webp" width="1040" alt="任务看板中的开发任务、依赖关系与已完成任务"></p>

## 约好下次运行的时间

写好一条消息，可以指定发送时间，也可以等 Agent 额度恢复后再发。每天要汇总分支改动、每周要整理维护清单时，可以在 **自动化 → 定时任务** 中设置项目、指令和运行频率。

<p align="center"><img src="docs/assets/readme/automation.webp" width="1040" alt="自动化页面中的每日变更摘要、每周维护清单及发布前文档检查示例"></p>

## 从手机访问自己的电脑

在 `v1.0.1-beta` 中，部署 `helico-bridge` 后，可在桌面「设置 → 远程访问」填写服务地址和登记令牌。Wails 移动 App 和 H5 网页共用该 HTTPS/WSS 服务。两端通过桌面「添加设备」授权，授权设备分别管理。旧绑定的飞书个人提醒继续投递，卡片链接打开 H5 中对应的任务或会话。[远程服务部署](build/remote-access/README.md)

## 把项目和团队接进来

- **工作项**支持通过插件同步 GitHub、Jira、Linear、禅道和 PingCode 等来源，再把选中的工作项导入任务。
- **智能体**可以保存角色指令、默认模型和工具配置，用于会话或委派。也能将只读问答角色接到 Slack、飞书、Lark 或钉钉，并指定可读项目和可提问成员。
- **后端位置**可以选择本机或 Linux SSH 服务器。Windows 上还可以选 WSL 2，使用目标环境里的项目目录、Git 和 Agent。本机与远程后端各自保存会话、任务和设置。
- **扩展与外观**可以按需配置 MCP、技能和原生 Go 插件。外观支持深浅配色、照片背景和桌面宠物。

---

## 从源码运行

准备 Go 1.26、Node.js 24、Corepack 和 Go Task。在目标平台上执行以下命令，构建并启动桌面端。

```bash
git clone https://github.com/run-bigpig/helico.git
cd helico
task run
```

仅构建可运行 `task build`，输出在 `bin/`。Linux 可使用 `task run TAGS=purego`，桌面运行需要 GTK 4 和 WebKitGTK 6。项目使用 Wails 3 承载窗口和 WebView，React 与 TypeScript 构建界面，Go 负责后台进程、数据和原生插件。各平台的打包入口见 [Taskfile.yml](Taskfile.yml)。

## 扩展资源与反馈

- [Go 插件发行列表](https://github.com/run-bigpig/helico-plugins/releases) · [插件 SDK](https://github.com/run-bigpig/helico-plugins/tree/main/sdk/plugin)
- [袖蝶宠物目录](https://github.com/run-bigpig/helico-pets/blob/main/catalog-v2.json) · [宠物创作指南](docs/branding/pets/creating-your-pet.md) · [Pet creation guide](docs/branding/pets/creating-your-pet.en.md)
- [反馈问题](https://github.com/run-bigpig/helico/issues/new) · [Apache 2.0 许可证](LICENSE)

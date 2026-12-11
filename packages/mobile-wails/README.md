# Helico 移动端 · Wails 重构

本目录用于 Wails 3 移动 App。首个可运行目标是 Android 真机通过 HTTPS 远程服务连接桌面 Helico，查看流式回复并处理审批。iOS 使用同一套 React 前端，平台构建、扫码、数据升级及生命周期在 iPhone 上单独核验。

## 工程与连接

| 规划位置 | 职责 |
| --- | --- |
| 本目录的 Go 入口与 `build/` | 组装 Wails 移动服务，生成 Android Gradle 和 iOS Xcode 工程。构建依赖与仓库锁定的 Wails v3.1.0 对齐。 |
| `frontend/` | React + TypeScript 的电脑列表、配对、会话、任务和设置页。接入 [共享客户端](../remote-client/README.md)，用 Wails 绑定收发 RPC。 |
| Go 服务及平台文件 | 管理设备密钥、Noise 客户端握手、网络连接、拍摄或选取图片、保存图片、生物识别和前后台事件。桌面 Agent 运行在配对的电脑上。 |

Go 通过统一服务上的 `wss://…/v1/phone/<id>` 连接并验证配对链接里的电脑公钥。首次连接时在客户端输入桌面生成的六位配对码，再由桌面授权。后续使用本机加密保存的设备身份重连。Go 服务负责网络、权限、本地加密缓存和系统交互，React 前端通过 `main.RemoteService.*` 绑定和 `helico:mobile:*` 事件收发数据，不直接连接桌面或统一服务。[网关帧格式](../../internal/gateway/link.go) · [协议向量](../protocol/src/mobile/noise-vectors.json) · [Wails Android 实现](https://github.com/wailsapp/wails/blob/v3.1.0/v3/ANDROID.md)

## 网页 H5

在仓库根运行 `corepack pnpm --filter @helico/mobile-wails build:web`，使用 `frontend/dist-web` 作为远程服务的 `www/`。APK 与 H5 共用 React 页面、会话状态和消息展示层。网页使用 `frontend/src/web/` 中的浏览器适配层，通过同源 WSS 与桌面建立 Noise 加密连接。

在桌面「远程访问」中为每个客户端分别生成链接，扫描或打开相应链接，在客户端输入桌面显示的六位配对码，再在电脑上授予查看或操作权限。网页凭据用不可导出的浏览器密钥加密后存入当前浏览器的 IndexedDB。网页不落盘保存会话、任务和图片数据。H5 可在 HTTPS 页面授权相机扫码，也可粘贴配对链接。二维码逐帧在浏览器内识别，完成或取消后释放相机。网页支持选择、拍摄和下载图片，并可在桌面独立撤销。APK 的生物识别锁使用原生能力。

## 与 Expo 的对比清单

旧客户端位于 `packages/mobile/`。本地 Git 对照提交为 `3bb744ae401d61887259d4abd0fd905ce0ab0bda`。使用相同的电脑数据和账号权限跑以下场景，为每行填写平台、旧版结果、Wails 结果、差异处置和证据位置。历史版本无法运行的场景要标出源码依据和 Wails 实测结果。

| 用户操作 | 比对重点 | 当前状态 |
| --- | --- | --- |
| 添加或切换电脑 | 扫码、粘贴和打开配对链接。过期、拒绝、撤销、再次配对。两台电脑的缓存和草稿隔离 | Android 深链、确认码与撤销已验。真实相机扫码待验 |
| 查看和操作会话 | 历史分页、流式增量、发送与排队、图片上传/预览/保存、重试、中断和继续。切后台、掉线后补取 | 共享逻辑测试覆盖流式、分页和重连。真机图片链路待验 |
| 处理请求和选择 Agent | 批准、拒绝、回答问题，另一端抢先处理。最近项目、模型与权限模式、自由会话交接、用量提示 | 共享工作区覆盖审批与回答。真实 Agent 会话和设备交接待验 |
| 管理任务 | 查看、创建、启动、取消、标记完成，从任务进入关联会话。只读账号刷新后仍无写权限 | Android 与 H5 实测同一任务可见、完成与权限隔离 |
| 隐私与本地数据 | App 锁、离线读取最近会话、忘记电脑清除缓存。迁移密钥、配对列表和锁设置时模拟中途退出及重试 | Go 宿主测试覆盖锁、旧数据导入和加密缓存。原签名安装覆盖升级待验 |
| 安装、升级和界面 | 冷启动、返回键、键盘及安全区、横跨断网的恢复、中英文、浅深色。Android 更新发现与下载安装、iOS 安装及覆盖升级 | Android 模拟器已安装并启动。应用内更新已迁移，系统安装流程与原签名覆盖升级待验。iOS 安装和真机外设待验 |

### 构建和旧数据

在仓库根目录安装 pnpm 依赖后进入 `packages/mobile-wails`。使用 Go 1.26 和 Wails CLI v3.1.0；生成脚本也接受 `WAILS3` 指定 CLI 路径。以下任务使用嵌入前端，不启动 Vite 开发服务器：

| 命令 | 用途 |
| --- | --- |
| `wails3 task test` | 运行 Go 宿主与网关集成测试，无需移动 SDK |
| `wails3 task android:build` | 交叉编译 ARM64 Go 库；可用 `ARCH=arm` 或 `ARCH=amd64` 切换架构 |
| `wails3 task android:run:device` | 构建 Debug APK，安装并启动；连接多台设备时用 `DEVICE_ID=<adb 序列号>` 指定设备 |
| `wails3 task android:package` | 构建 `bin/helico-<版本>-android-arm64-v8a.apk`。`android:package:fat` 和 `android:bundle` 分别生成跨架构 APK 和 AAB |
| `wails3 task ios:xcode` / `ios:run` | 生成 `build/ios/xcode/main.xcodeproj`，或构建并启动已开启的模拟器；`ios:build` 只构建 |
| `wails3 task ios:package` / `ios:package:ipa` | 构建真机应用或归档并导出 IPA；设置 `DEVELOPMENT_TEAM`，导出时另设 `EXPORT_OPTIONS_PLIST` |

Android 构建需要 JDK 17、Android SDK 36 和 NDK `29.0.14206865`。覆盖 ARM64、ARMv7 和 x86_64。发布时设置 `HELICO_REQUIRE_RELEASE_KEY=1`，并通过 `ANDROID_KEYSTORE_FILE`、`ANDROID_KEYSTORE_PASSWORD`、`ANDROID_KEY_ALIAS` 和 `ANDROID_KEY_PASSWORD` 提供签名配置；否则未提供密钥时 APK 使用调试签名。iOS 构建需要 macOS 和完整的 Xcode；模拟器目标为 Apple Silicon。两端发布时都可通过 `HELICO_MOBILE_VERSION` 和 `HELICO_MOBILE_BUILD` 设置版本和构建号。

Go 宿主通过了 WSS 配对与重连测试。旧记录仅含局域网地址时，App 会要求使用桌面生成的新二维码重新配对。Android 37 x86_64 模拟器已从安装包核对双端确认码，并在撤销飞书账号后读到新任务。iOS 已生成 Xcode 工程，编译、签名和真机行为待核验。[Android 模板](https://github.com/wailsapp/wails/blob/v3.1.0/v3/internal/commands/build_assets/android/app/build.gradle) · [iOS 构建](https://github.com/wailsapp/wails/blob/v3.1.0/v3/IOS.md)

覆盖升级沿用 `dev.helico.mobile`，Android 校验原签名和更高的版本号，iOS 校验签名团队和钥匙串访问组。在已配对且开启 App 锁的旧安装上测试。旧版将 `phone-key`、`computers`、`settings` 写入 Expo SecureStore，聊天缓存按电脑公钥分文件。验证新宿主能否实际读回。迁移成功后再标记完成。读不到旧密钥时提示重新配对，旧电脑上的失效授权可撤销。解锁验证先于展示缓存内容。

### Android 应用内更新

App 打开后每天检查一次项目 GitHub Releases，也可在「设置 → 应用更新」手动检查。沿用 `mobile-v<version>` 标签和 `helico-<version>-android-<abi>.apk` 附件名称；通用包用 `-android-universal.apk` 或 `-android.apk`。APK 的 `versionName` 须与标签中的版本一致，`versionCode` 须高于已安装版本。下载前要求 GitHub 附件的 SHA-256 摘要，或同一发行版 `SHA256SUMS` 中对应附件的校验值。

检查不会下载 APK 或发起安装。用户先点「下载」，校验通过后再点「打开安装程序」。如果 Android 要求授权安装来源，用户需要在系统设置中授权，返回后再次打开安装程序，并在其中确认安装。真机待核对从发现、取消下载和重新下载，到授权、拒绝安装和原签名覆盖升级的完整流程。

桌面「远程访问」通过 `mobile-latest` 发布里的 `helico-android.apk` 直接下载安装包。将 `mobile-latest` 标记为预发布。每次发布 Android 版本时，把同一份签名后的通用 APK 以固定文件名替换该附件。[固定下载地址](https://github.com/run-bigpig/helico/releases/download/mobile-latest/helico-android.apk)

### 完成比对后删除 Expo

1. 将上表每项结论记录为「通过」「有意调整及原因」或「待修复」。修复回归并复验后关闭待修复项。把设备/构建版本和证据放在旧目录之外，将仍需使用的图标、文案、协议样本和本地测试移到实际维护它们的模块。
2. 在迁移收尾变更中删除整个 `packages/mobile/`，包括 Expo 入口、配置、插件、依赖声明和专用打包脚本。检查 workspace、锁文件、CI、安装更新入口与文档引用，移除实际残留的 Expo 引用。共享的 `@helico/protocol/mobile` 与 Go 网关继续供新客户端使用。
3. 从干净检出构建 Wails 移动包，复跑配对、会话、审批和升级抽查。以 Git 对照提交和比对记录追溯旧实现。

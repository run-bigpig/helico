# Helico 移动端前端

在仓库根目录运行 `pnpm --filter @helico/mobile-wails test`、`pnpm --filter @helico/mobile-wails typecheck` 和 `pnpm --filter @helico/mobile-wails build`。构建入口为 `index.html`，Wails 嵌入 `dist/`。Vite 开发服务器不提供原生服务；配对、相机、锁屏和出入后台需在 Wails 移动宿主验证。

`src/wails.ts` 封装 `main.RemoteService` 的方法和事件。Go 服务负责统一 HTTPS/WSS 连接、设备身份、系统身份验证与数据存储。前端不直接连接中转服务。电脑内的会话、任务、请求和图片使用 `@helico/remote-client`。前端仅在已解锁时读缓存，按已配对电脑隔离缓存和通知，断线后关闭写操作，重连后采用新的授权。

测试覆盖配对确认与取消、锁屏期间的缓存隔离、跨电脑的迟到 RPC 和事件、断线后的权限刷新、撤销以及 Wails 绑定参数。原生平台和覆盖安装的验收入口见上一级文档。Android 自动更新未接入前端，当前原生服务未提供对应绑定。

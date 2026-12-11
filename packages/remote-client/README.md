# 远程客户端共享代码

此包供 [Wails 移动端](../mobile-wails/README.md) 与 [网页 H5](../mobile-wails/README.md#网页-h5) 共用。共享工作区显示任务、流式会话、图片附件和待处理的审批及提问。客户端沿用 [RPC 客户端类型](../protocol/src/client.ts) 和 [远程允许调用的方法](../protocol/src/mobile-access.ts)；仅桌面 Core 裁决权限和业务操作。

| 职责 | 行为约定 |
| --- | --- |
| 传输接入 | 由宿主提供已授权的 RPC 调用、通知订阅与断线信号。Wails 用 Go 服务与事件，H5 用现有 WebSocket/Noise 客户端。登录、扫码、系统锁、缓存介质由各宿主提供。 |
| 会话与任务 | 复用协议校验与聊天合并逻辑。电脑切换会清除列表、草稿、附件和订阅；晚到的回复或通知不会进入新连接。 |
| 断线恢复 | 宿主传入重新授权的连接。工作区重新读取列表和当前会话；发送结果不确定时按原消息引用核对，只有普通或排队消息仍在同一 Agent 会话时才允许用户主动用原引用重试。发到当前轮次的消息不会在后来轮次重试。审批被另一端处理后刷新原会话。 |
| 离线缓存 | 同一台电脑离线时保留只读内容；宿主可提供该电脑的加密缓存。缓存不包含私钥、图片字节或待执行的写请求。锁定、解绑或退出登录时，宿主卸载工作区。 |

```tsx
import { RemoteWorkspace } from '@helico/remote-client'
import '@helico/remote-client/styles.css'

<RemoteWorkspace rpc={rpc} computer={name} computerId={id} access={access} online={online} />
```

`rpc` 提供 `Pick<RpcClient, 'call' | 'on'>`。重连时传入新对象，或将 `online` 更新为 `false` 后再改为 `true`。App 和 H5 都应传入稳定且唯一的 `computerId`，不能用显示名称代替。飞书卡片可用 `target` 指定会话、请求或任务；移动端可用 `backRef`、`pickImage`、`saveImage` 对接原生操作。宿主可通过 `cache` 和 `onCacheChange` 读取及保存快照。

本地检查：`pnpm --filter @helico/remote-client run build` 和 `pnpm --filter @helico/remote-client run test`。

## Expo 对照

按 [Wails 移动端对比清单](../mobile-wails/README.md) 查看了 Expo `3bb744ae401d61887259d4abd0fd905ce0ab0bda` 与当前宿主、共享工作区源码。设备与网络实测记录见[联合验收](../../docs/remote-access/ACCEPTANCE.md)。

| 场景 | 源码对照和待验收项 |
| --- | --- |
| 添加或切换电脑 | 两端宿主都支持扫码、粘贴、配对链接、确认码和忘记电脑。工作区按电脑隔离内存草稿；宿主处理配对、授权撤销和缓存清除。真机仍须核对冷启动链接、过期、拒绝、撤销和重新配对。 |
| 会话 | 工作区可分页、合并流式回复、发送或排队、恢复停止的自由会话、中断、重试和查看委派请求。可在 Agent 明确支持时把消息发到当前轮次。图片使用内联预览，而非 Expo 的全屏图片查看器；Wails 原生选图和保存的绑定限制为 4 MiB，共享上传上限为 10 MiB。真机仍须核对相机、图库、保存权限和跨断网恢复。 |
| 请求和 Agent | 在会话中处理审批和提问，不复刻 Expo 列表卡片上的快捷审批。新会话使用最近项目，可在所有项目都是 Git 仓库时创建工作树，并可先填首条文本或先创建空会话。新会话和符合条件的自由会话移交支持 Agent、模型、权限模式和推理强度；移交要停止运行时另行确认。用量提示显示在新建、移交和聊天处，不复刻 Expo 首页的用量总览；无法确定所用账号时不猜测。旧 Core 是否支持移交由 RPC 裁决，当前宿主不向共享工作区传入功能清单。 |
| 任务 | 查看、创建、按任务已保存的模式启动、取消、标记完成，并可进入关联会话。只读连接不能执行写入。远程工作区不编辑任务的启动配置。 |
| 隐私与本地数据 | Wails 宿主在进入后台时断开连接，已开启 App 锁时立即上锁，区别于 Expo 的 60 秒宽限。工作区只缓存会话、任务和历史页，不缓存草稿、图片字节、用量或待执行写入。真机覆盖升级仍须核对 SecureStore 身份、电脑列表、锁设置和历史缓存的迁移、失败回退及重试。 |
| 安装、升级和界面 | Android 更新支持发现版本、校验下载、打开系统安装程序。通用 APK 包含 ARMv7、ARM64 和 x86_64，调试签名包已在 Android 37 模拟器安装并冷启动。原签名覆盖升级、iOS 构建安装和真机交互仍待验收。 |

证据入口：`tests/session.test.ts`（共享 RPC、会话和权限）、`../mobile-wails/frontend/src/session.test.ts`（原生绑定的客户端模拟）、`../mobile-wails/service_test.go`（Go 宿主）。Expo 保留作为设备验收对照。

# 远程客户端与飞书提醒

统一服务由 `cmd/helico-bridge` 启动。根路径提供 [袖蝶 H5](../../packages/mobile-wails/README.md#网页-h5)。APK 和 H5 的设备授权均由桌面生成，经过一次性配对密钥、Noise 握手、在客户端输入桌面生成的六位配对码，再由桌面批准。H5 仅接入与网页同源的 WSS，桌面连接和接收中转的握手保持原协议。

| 数据 | 保存位置 |
| --- | --- |
| 电脑登记 | 服务端 `computers.json` |
| 既有飞书提醒绑定 | 服务端 `feishu-bindings.json` |
| 机器人投递 | 启用机器人时使用服务端 `feishu-bot.sqlite` |
| 设备授权和工作区数据 | 桌面 Core |

飞书个人提醒沿用已有收件人，卡片直接链接 H5。仅通过桌面授权的 APK 和 H5 设备能访问 Core。飞书机器人配置可省略。部署和反向代理示例见 [远程服务部署](../../build/remote-access/README.md)。

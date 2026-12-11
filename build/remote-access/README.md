# Helico 远程服务部署

一个 Linux 服务进程承接移动 App 和 H5 网页，已有飞书个人提醒可继续使用。压缩包中的 `helico-bridge` 和 `www/` 应一起升级。程序默认读取同目录的 `www/`，也可用 `-web-dir` 指定位置。电脑主动连出，服务器只需提供一个 HTTPS/WSS 入口。

1. 准备 HTTPS 域名，例如 `remote.example.com`，并生成至少 32 字符的电脑登记令牌，例如使用 `openssl rand -hex 32`。
2. 在服务进程的私有环境设置 `HELICO_ENROLLMENT_TOKEN`，仅用于桌面首次登记。已有飞书个人提醒的部署继续保留 `HELICO_FEISHU_APP_ID`、`HELICO_FEISHU_APP_SECRET` 和 `HELICO_FEISHU_TENANT_KEY`。使用 APK 和 H5 的新部署可省略这三个飞书配置。
3. 展开压缩包并启动进程。以下示例由同机反向代理提供 TLS。将示例域名和数据目录换成实际值，确保运行账号可写数据目录。

```sh
./helico-bridge -host 127.0.0.1 -port 7830 \
  -origin https://remote.example.com -data /var/lib/helico-bridge
```

宿主机 Nginx 的 HTTPS 虚拟主机可使用以下配置。保留公网 Host 以匹配 `HELICO_PUBLIC_ORIGIN`，并转发 WebSocket 升级请求。桌面端通过 `GET /v1/health` 识别远程服务。升级时请同步更新桌面端和中转服务，沿用原数据目录以保留电脑登记和设备授权。

```nginx
location / {
    proxy_pass http://127.0.0.1:7830;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 120s;
}
```

进程也支持直接提供 TLS。将上面的 `-host 127.0.0.1 -port 7830` 换成 `-host 0.0.0.0 -port 443 -tls-cert /path/fullchain.pem -tls-key /path/privkey.pem`，并为服务账号配置监听端口及读取私钥所需权限。每个数据目录由单个实例写入。备份时停止服务或做一致性快照，保留电脑登记、账号绑定及机器人的 SQLite 投递记录。

## 用 Docker 运行

Linux 发布包内附应用镜像的 Dockerfile。选择与部署机器相同的架构，在解压目录构建。以 AMD64 为例，ARM64 将以下命令中的 `amd64` 换成 `arm64`。

```sh
tar -xzf helico-bridge-linux-amd64.tar.gz
docker build --platform linux/amd64 -t helico-bridge:local ./helico-bridge-linux-amd64
```

在发布包目录之外创建私有的 `bridge.env`，填写 `HELICO_ENROLLMENT_TOKEN` 和 `HELICO_PUBLIC_ORIGIN=https://remote.example.com`。飞书个人提醒的配置按需保留。容器默认在所有网络接口提供 HTTP，端口为 7830。以下示例只把端口发布到宿主机回环地址，供宿主机 Nginx 访问。若 Nginx 也运行在 Docker 中，把两个容器加入同一个自定义网络，用 `proxy_pass http://helico-bridge:7830;`，即可省略端口发布。

仅启用飞书个人提醒时需要挂载系统 CA 证书包，供容器校验飞书 API 的 HTTPS 证书。

```sh
sudo install -d -m 0700 -o 65532 -g 65532 /srv/helico-bridge/data
docker run -d --name helico-bridge --restart unless-stopped \
  -p 127.0.0.1:7830:7830 --env-file ./bridge.env \
  --mount type=bind,source=/srv/helico-bridge/data,target=/var/lib/helico-bridge \
  helico-bridge:local
```

镜像以 UID/GID `65532:65532` 运行。宿主机数据目录保存电脑登记、账号绑定和机器人投递队列。升级时沿用原来的挂载。旧部署使用命名卷的，继续使用原卷。也可由应用直接提供 TLS：使用 Docker 端口映射 `-p 443:7830`，将证书目录只读挂载到 `/certs`，并在镜像名后传入 `-host 0.0.0.0 -port 7830 -tls-cert /certs/fullchain.pem -tls-key /certs/privkey.pem`。

## 绑定和验证

- 在电脑 Helico 的「设置 → 远程访问」填写 HTTPS 服务地址和登记令牌，点击「保存并连接」。显示「已连接」后再添加配对。
- 在桌面点击「生成配对链接」，选择「移动 App」或「网页端」。App 和 H5 都可在配对页扫码，也可打开对应的配对链接。在客户端输入桌面显示的六位配对码，再从桌面授予仅查看或可操作权限。为第二个客户端重新生成链接。
- APK 和 H5 都通过 `/v1/phone/<电脑标识>` 建立 Noise 加密连接。桌面可以分别撤销两端设备。H5 仅连接承载网页的 HTTPS 域名，设备凭据加密保存在当前浏览器。浏览器清理站点数据后需要重新配对。
- 已有飞书个人提醒记录仍按原收件账号投递，卡片链接打开 H5。浏览器须单独完成电脑授权。原飞书八位配对码已停用。

从源码构建可在仓库根运行 `corepack pnpm install --frozen-lockfile` 和 `bash build/remote-access/package.sh amd64`，得到 `bin/helico-bridge-linux-amd64.tar.gz`。ARM64 服务器使用 `arm64`。

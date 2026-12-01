# 按需加载的宠物资源包

内置袖蝶的姿态、步态、脸部材质和打字图集随应用提供。社区资源按 `HELICO_PET_REPOSITORY` 指定的仓库目录展示，默认使用 `run-bigpig/helico`。目录更新后，用户点击「下载并使用」即可安装选中的图集。

## 边界

- `packages/protocol/src/pet.ts` 定义 Format 1、图集和头眼参数、目录、安装状态及 RPC 的数据契约。
- `internal/pets` 负责目录缓存、下载、取消、安装记录、更新、移除和本地读取，并校验 ZIP、大小、SHA-256、图片尺寸和包身份。
- renderer 使用 `pet-library.ts` 取得安装状态与资源，通过 `PetResourceCache` 共享当前挂载消费者的图集 Blob URL；最后一个消费者离开时撤销 URL。

客户端在 core 声明 `pets` 功能后调用 `pets.list/install/cancel/remove/read`，并订阅 `pets.changed`。离线和连接旧 core 时，桌面可直接使用内置袖蝶。

## 分发与本地目录

目录地址固定为 `https://raw.githubusercontent.com/<owner>/<repo>/main/catalog-v2.json`，附件使用同仓库 GitHub Release 的固定版本 URL。每项含名称、描述、预览图、版本、字节数和 SHA-256。离线时沿用最后一次成功获取的目录。首次启动时可以直接使用内置袖蝶。

安装位置为 `HELICO_HOME/pets/`，默认即 `~/.helico/pets/`：

```text
pets/
  catalog.json
  installed.json
  sample-moth/1.0.0/
    manifest.json
    poses.webp
    walk.webp
    face.webp
```

下载文件先在内存中受限读取，校验后写入暂存目录，最后原子切换安装记录。下载、校验或写入失败时不替换旧安装；重试不会沿用半包。同一宠物的重复请求共用正在进行的安装。

下载只接受 `HELICO_PET_REPOSITORY` 指定仓库的 HTTPS Release URL。ZIP 最多 4 MiB。根目录包含 manifest 和三张规定尺寸的 WebP，使用打字动作时另含两张打字图集。校验会拒绝 JS、目录、重复文件、符号链接或越界路径。每张图片最多 2 MiB，先核对摘要和尺寸再交给 renderer。预览图仅接受尺寸受限的 PNG 或 WebP。

## 使用与内存

选择已安装版本可直接使用本地数据。有新版本时可通过「更新并使用」升级。移除当前宠物后，桌面回退到内置袖蝶。如果下载过程中另选了宠物，完成下载后继续使用最新选择。

设置中的可选宠物卡片使用小图预览。实际显示宠物时才读取和解码完整图集。关闭主舞台或打开设置时，主舞台释放可选图集引用。设置预览按需要加载，共享加载避免重复读取。撤销 Blob URL 会释放应用引用，浏览器按其缓存策略回收纹理。

Format 1 的动作和网格与现有引擎相同。资源包通过 JSON 提供站立和步态锚点、各姿势的眼睛与颈部参数、材质取样位置及眼睛渲染类型，原有头身比例、步频、眨眼、转身、跳跃和探头逻辑共用。

## 资源仓库与开发

「袖蝶 · 青翎」使用本工程的 Blender 渲染脚本生成图集和 manifest，再打包成 ZIP、预览及 `catalog-v2.json`。在同一组图集上重复打包，ZIP 文件顺序、时间及摘要一致。发布后用新的版本号交付内容变更。[生成命令](README.md)

已有 WebP 图集和 `manifest.json` 时，可直接用 `package_pet.py` 打包。脚本重算摘要，从站姿生成预览，并支持指定 GitHub 发布仓库。[创作指南](creating-your-pet.md) · [公开打包脚本](https://github.com/run-bigpig/helico/blob/main/build/pet-art/package_pet.py)

本地联调可将生成的 `catalog-v2.json` 复制为同目录的 `catalog.json`，再让 `HELICO_PET_DIRECTORY` 指向该目录。core 从本地目录读取目录清单和 ZIP，并执行同样的包校验、版本安装和 renderer 加载。

独立游乐场默认不连接 core，仅展示内置宠物；提供原有 `?port=&token=` 参数时连接轻量客户端模式，可检查完整的资源包流程。正常桌面开发版继续从 preload 获取 core 地址。

发布时先上传附件并验证摘要，再更新 `run-bigpig/helico` 的 main 分支根目录。更新目录时合并其他有效条目。[公开目录](https://github.com/run-bigpig/helico/blob/main/catalog-v2.json) · [青翎附件](https://github.com/run-bigpig/helico/releases/tag/helico-jade-v1.0.0)

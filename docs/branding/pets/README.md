# 袖蝶桌宠

袖蝶是 Helico 唯一的内置桌宠。角色把 Logo 的四片琥珀折面翼变成有厚度的树脂造型，搭配暖白陶瓷身体、焦糖色触角和会跟随光标的眼睛。角色设计参考了 Gemini UI 对小尺寸轮廓、材质和配色的建议。[角色预览](helico-preview.webp) · [Helico Logo](../../../frontend/src/assets/helico.svg)

设置 → 宠物可调整活跃程度和尺寸。旧官方款 Clay、Moss、Zip 和「袖蝶 · 暮色」已退役，选中旧款的桌面会自动改用袖蝶。社区资源包仍可安装。[资源包说明](resource-packs.md) · [创作指南](creating-your-pet.md) · [English](creating-your-pet.en.md)

## 模型与图集

渲染脚本定义角色网格、材质、灯光和各姿态。运行它需要 Blender 4.5 和安装了 Pillow 的 Python 3。[渲染脚本](../../../build/pet-art/render-helico.py)

```bash
python3 build/pet-art/render-helico.py --blender /path/to/blender
```

使用 `--model` 可导出供 Blender 编辑的站姿 `.blend`，使用 `--frames` 可保留单帧 PNG 供检查。

「袖蝶 · 青翎」是可从目录下载的碧绿配色，沿用内置袖蝶的网格、眼睛和动作。下列命令生成其图集、ZIP、预览和目录条目。[青翎资源包](https://github.com/run-bigpig/helico/releases/tag/helico-jade-v1.0.0)

```bash
python3 build/pet-art/render-helico.py --blender /path/to/blender --variant jade \
  --out bin/pet-art/jade --release bin/pet-art/release
```

应用直接读取 Format 1 的透明 WebP 图集。姿态和步态图集每格 256 × 256。[内置资源](../../../frontend/src/assets/pets/helico)

| 文件 | 内容 |
| --- | --- |
| `poses.webp` | 4 × 4 格，前三行用于站立、等候、工作、查看、失落、挥手、跳跃、坐下、打盹、攀附、探头和冲刺，末行用于飞行扇翅 |
| `walk.webp` | 4 × 3 格，十二帧朝右的完整侧身步态，向左行走时镜像 |
| `face.webp` | 眨眼与视线追踪用的脸部材质 |
| `typing.webp` 和 `typing-base.webp` | 敲键盘姿势和干净底图，运行时分别带动两只手臂 |
| `manifest.json` | 姿态与步态锚点、眼睛坐标、打字支点和图片校验摘要 |

## 开发预览

运行 `corepack pnpm --filter helico dev`，使用 Vite 显示的本地地址打开下列入口。

- `/#pet-settings` 显示宠物设置和当前款式。
- `/#pet-playground` 使用与桌面一致的皮肤和舞台，可切换工作、等候等状态，检查拖拽、让路和减少动态效果。

窗口失焦或操作系统启用减少动态效果时，舞台暂停连续动作。行走时播放完整侧身图集，起步和停步时短暂淡入淡出。探头复用站姿头部。飞行动画只在实际腾空时扇翅。

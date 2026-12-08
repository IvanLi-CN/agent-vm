# Agent VM 品牌资产

本目录是 Agent VM Logo 的矢量源文件。颜色、留白、最小尺寸与使用禁忌以 [DESIGN.md](../DESIGN.md) 的“标识”一节为准。

`web/public/` 与 `docs-site/public/` 中的同名标记、反白标记与 favicon 是应用构建副本；更新时同步替换并以本目录为准。

## 海报

`posters/` 收录 4:5 竖版产品海报，覆盖亮色、暗色与中英两种语言。四张共用同一套排版：顶部空带承载反白标识，其下依次是标签行、主标题、副题、两根能量柱与方块、获取/释放药丸、四张要点卡和页脚。

| 文件 | 主题 | 语言 |
| --- | --- | --- |
| `posters/agent-vm-en-light.png` | 亮色 | 英文 |
| `posters/agent-vm-en-dark.png` | 暗色 | 英文 |
| `posters/agent-vm-zh-light.png` | 亮色 | 中文 |
| `posters/agent-vm-zh-dark.png` | 暗色 | 中文 |

规格：960×1200，8-bit sRGB PNG。

制作口径：

- 背景由图像模型生成，按 2:3 出图后裁切为 4:5；文字在生成阶段直接落在图上，不用排版软件二次拼字。
- 标识不交给模型：生成时顶部预留约 26% 的空白带，成图后把 [标识矢量](agent-vm-lockup.svg) 的反白版（`#E6EBEB` / `#5CB9CE` / `#E07A5F`，取自 [DESIGN.md](../DESIGN.md) 深色主题）以 510×141 合成在 `+225+24`。
- 裁切取 1024×1280 窗口后缩放到 960×1200；窗口起点按标签行位置对齐，四张保持一致。
- 文字一律白色；暗色版只用一道连续暗场，不叠加多段遮罩。
- 亮色版以英文为基准，中文版与暗色版均以英文原图作图像参考，保持成套的构图与光位。

模型原图（带标识前的 1024×1535 输出）属生成中间产物，留在 `posters/raw/` 且不入库；成片已含标识，可独立使用。

## 社交预览

`social/` 收录 1280×640 的横版社交预览卡，用于 GitHub 仓库 Social preview、X 与 LinkedIn 的分享卡片。

| 文件 | 主题 | 语言 |
| --- | --- | --- |
| `social/agent-vm-en-light.jpg` | 亮色 | 英文 |
| `social/agent-vm-en-dark.jpg` | 暗色 | 英文 |
| `social/agent-vm-zh-light.jpg` | 亮色 | 中文 |
| `social/agent-vm-zh-dark.jpg` | 暗色 | 中文 |

规格：1280×640（2:1），8-bit sRGB JPEG，单张 200–270KB。GitHub 社交预览上限 1MB，全彩 PNG 会超出，故用 JPEG。

版式：左侧 45% 放标识与文案，右侧 55% 放台面、两根能量柱与方块；台面横贯下方并向右、向下出画。文字左缘落在 84–95px，全部位于 X（两侧各裁 29px）与 LinkedIn（两侧各裁 70px）的安全区内。

文案：

- 英文：`ONE MACHINE` / `ONE LEASE`、`Nested Incus system containers`、`LEASE-BOUND · LINUX HOSTS · AUDITED CONSOLE`
- 中文：`一台机器` / `一份租约`、`嵌套 Incus 系统容器`、`受租约约束 · 普通主机 · 可审计管理台`

制作口径：

- 图像模型按 3:2 出图（provider 无 2:1 枚举），裁 1536×768 窗口后缩放到 1280×640。
- 文字由模型直出，字号在提示词里以画面高度百分比约束（标题约 5–6%），不使用排版软件二次拼字。
- 标识同样不交给模型：成图后把 [标识矢量](agent-vm-lockup.svg) 的反白版以 340×94 合成在 y 44，左缘与各自标题对齐（英文 69、中文亮色 77、中文暗色 66）。
- 中文版按同一版式与光位单独生成，与英文版构成一套。

模型原图留在 `social/raw/` 且不入库。GitHub 的 Social preview 没有 API，需在 Settings → Social preview 手动上传；推荐用 `social/agent-vm-en-light.jpg`。

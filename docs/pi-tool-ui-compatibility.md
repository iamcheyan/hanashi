# Pi 工具调用界面兼容规范

基准：本机 Pi Coding Agent `902cd68` 的交互式终端实现。

## Pi 的显示方式

Pi 不会把一轮中的多次工具调用合成一个不可分辨的输出块。每个工具调用有独立的执行卡片，按发生顺序放在会话中；卡片默认紧凑显示，因此连续读取很多文件时仍容易浏览。

- 调用参数按工具类型渲染。通用参数摘要默认限制在 100 个字符，展开后按字段换行。内置 `read`、`bash`、`find`、`grep`、`ls`、`edit`、`write` 各自提供专用 renderer。
- 普通工具输出默认显示前 10 行；bash 输出默认显示最近 20 行。被折叠时显示隐藏行数。
- `Ctrl+O` 全局切换工具输出展开/折叠；展开状态应用于现有和新出现的工具卡片。结果区域也可点击切换。
- 执行开始后显示运行状态和计时；支持部分结果的工具可在完成前更新卡片。bash 输出逐块刷新，完成后显示耗时、退出状态和截断提示。
- 工具失败状态、耗时、参数和结果属于同一张卡片。`write/edit` 的差异预览由专用 renderer 展示。

实现参考：

- `packages/coding-agent/src/modes/interactive/components/tool-execution.ts`
- `packages/coding-agent/src/modes/interactive/components/bash-execution.ts`
- `packages/coding-agent/src/core/tools/renderers/{read,bash,find,grep,ls,edit,write}.ts`
- `packages/coding-agent/src/core/keybindings.ts` 中的 `app.tools.expand`（默认 `Ctrl+O`）

## Hoshi 对齐要求

Hoshi 保留自身 `chat`、默认 `readonly`、显式 `full` 模式、路径边界和审批策略；本规范只对齐终端呈现，不改变工具执行权限。

1. 一次工具调用对应一个独立卡片，卡片包含工具名、关键参数、执行状态、结果预览、耗时和错误。
2. 对参数摘要做有界显示；展开时显示完整参数。调用字段应按工具显示重点，例如 shell 命令、read 路径/范围、grep 查询、find pattern、write/edit 目标路径。
3. 默认折叠长结果并显示隐藏行数；普通工具预览 10 行，shell 预览最近 20 行。`Ctrl+O` 全局展开/折叠，状态同时作用于当前及后续卡片。
4. 新卡片在执行开始时出现，运行期间显示状态；返回部分结果时更新卡片；完成时更新状态、耗时及截断/错误信息，不再另起一行重复摘要。
5. 多个卡片按调用顺序呈现，不将每个文件的完整内容全部铺在聊天历史中。模型仍收到工具完整结果，不受视觉折叠影响。
6. `write/edit` 的 diff 放入同一调用卡片；折叠规则与其他结果一致。窄终端需换行，不破坏输入区、状态栏、滚动或会话阅读模式。

## Hoshi 实现状态

Hoshi 的全屏终端现在为每次工具调用建立独立卡片，展示按工具类型生成的标题和摘要参数；展开后显示完整参数和结果。普通工具默认预览 10 行，shell 预览最近 20 行；`Ctrl+O` 全局切换现有和后续卡片的展开状态。卡片显示运行耗时、成功/失败状态，shell 标准输出和错误输出会在运行中刷新；`write/edit` diff 收在对应卡片里。

这项实现仅改变终端显示，不改变送给模型的完整工具结果、session 内容或 harness 权限。Hoshi 保留自己的配色和终端布局；Pi 的内置各工具 renderer 在图像输出、复杂 diff 格式及错误细节上的专属样式尚未逐项做到逐字符相同。还需在 PTY 中对照连续调用、快捷键、长输出、窄屏、滚动和生成中切换阅读模式。

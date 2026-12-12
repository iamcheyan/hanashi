# Hoshi 与 Pi harness 兼容性

行为基准为本机 pi-mono 提交 `902cd68`。会话格式和原文件保护见 [Session 兼容标准](session-compatibility.md)。

| 范围 | 当前实现 | 剩余差异与验收 |
| --- | --- | --- |
| 消息队列 | Enter 提交 steering，Alt+Enter 提交 follow-up。工具批次结束后取 steering，运行即将结束时取 follow-up，两队列分别支持逐条和批量。忙碌编辑器可带附件、取回待发消息和保留草稿。 | 已覆盖准备下一轮和结束压缩期间到达的 steering、取消和报错。重试及超限恢复进入下一次请求前也会检查 steering。Pi 扩展钩子和 Bash/custom 消息队列的时序仍待对齐。队列取回和附件仍需完整 PTY 验收。Pi 源码见 `packages/agent/src/agent-loop.ts`。 |
| 会话 | 终端、非交互和 Web 使用 Pi v3 树状 JSONL。默认路径、sessionDir 覆盖优先级按 Pi 解析。CLI 支持路径、ID、前缀、最近会话和完整树 fork。外部会话 fork 会带来源标签。 | 外部 Pi CLI 双向互操作已覆盖文本、PNG、工具历史与源文件哈希。完整树分支摘要及共享目录同 ID 冲突仍需更多 fixture。 |
| 模型上下文 | 每次 provider 请求从 Pi 活动投影重建历史；system 更新折叠，运行开始时把可执行工具集的增删写入 system entry，启动时会从活动路径恢复模型、受支持的 provider 和 thinking 开关。支持自定义 endpoint/Bedrock 入口。 | Anthropic 原生 API 会保存返回的 thinking 与签名，并按原块顺序回放同一模型的 signed/redacted thinking。切换模型时过滤旧模型的 thinking。OpenAI reasoning、其他 provider 的私有 metadata、动态扩展工具装载和原位 system 更新仍待适配。 |
| 压缩与重试 | 终端、Web 聊天和语音共用 `internal/store/pi_compaction.go`。按阈值检查、压缩旧记录或切分长轮次。超限时写入 `context_edit` 以从模型上下文排除失败尝试，压缩后最多重试一次。 | 已处理显式超限、接近窗口且零输出的截断，以及低于已配置输出上限的截断。Web 模拟服务已验证首次超限后使用摘要续接、第二次超限后停止，以及只写一条 `compaction` 和一条 `context_edit`。读取 Pi 全局和项目的 compaction 与 retry 设置，包括逐模型上下文保留量。部分供应商判定、摘要提示和扩展事件仍待对齐。源码见 `packages/coding-agent/src/core/agent-session.ts` 和 `packages/ai/src/utils/overflow.ts`。 |
| 工具和调度 | Hoshi 提供 chat、readonly、full 模式。截断的工具参数会生成错误结果。任一工具声明必须顺序执行时，整个批次按调用顺序执行并逐条写入工具结果。并行批次按完成顺序发出完成回调，工具结果仍按调用顺序写入。 | Pi 的工具名和参数、参数校验、进度事件、终止批次规则及扩展钩子仍有差异。full 模式的 shell 命令现在和 Pi 一样直接执行；Hoshi 仍额外确认工作区外写入。详见 [Harness 授权](harness.md)。 |
| 文件操作 harness | 文件工具参数名、默认数量限制、上下文搜索、常见图片格式、旧式 edit 参数、BOM 与原换行保留已按 Pi 语义调整。 | **仍存在行为差异。** Hoshi 默认保留 readonly，只向模型提供只读工具；Pi 默认提供 `read/bash/edit/write`。Pi 的 `defaultTools` 可配置工具选择，但不能把 Hoshi 自动升级到 full。即使用户显式启用 full，工作区外的 write/edit 仍经过 Hoshi 授权；shell 命令与 Pi 一样直接执行。`find` 缺少 fd 时的枚举与 ignore 边界、`grep` 的 Go 回退正则方言和错误文本、Photon 的像素编码差异、Hoshi 硬上限，以及复杂 edit diff/error 格式仍不完全等同 Pi。Hoshi 的只读工具按 `hoshi.chat.readOutside` 限制路径，Pi 默认路径工具允许绝对路径。逐项差异见下表。 |
| 项目资源、扩展与协议 | 已加载全局及祖先目录项目指令，支持 Hoshi 自有插件。 | Pi Skills、模板、资源信任、扩展事件和 SDK/RPC/JSON 协议待逐项对齐。对照 `core/resource-loader.ts`、`core/extensions` 和 `modes`。 |

Pi CLI 1.4.0 与 Hoshi 经本地模拟 provider 实测双向文本续接及 PNG 回放、工具历史续接，Hoshi 继续后的 fork 可由 Pi 重开。另已核对 fork 的 cwd、来源路径及 Pi 源文件哈希。此前全量测试、race、vet、Windows/macOS 交叉构建和 chat-window PTY 检查已运行。下一轮准备期间到达的 steering 有单元回归。共享默认目录下的双向文本续接已用此前构建重测，Pi 源文件通过 SHA-256 校验，Pi 能继续打开 Hoshi 的 fork。**本轮文件 harness 对齐没有重新运行 Pi CLI 互操作**；仍需真实 Pi CLI 做 overflow/compaction、跨供应商 thinking、完整树、授权拒绝和文件工具结果的逐项双向验证。

## 上游对照点

- `packages/agent/src/agent-loop.ts` 的 `runLoop`、`executeToolCallsSequential` 和 `executeToolCallsParallel` 对应 Hoshi 的 `internal/chat/tools.go`。验收时比较 steering 和 follow-up 的取出顺序，以及工具回调和 JSONL 写入顺序。
- `packages/coding-agent/src/core/agent-session.ts` 的 `_handlePostAgentRun`、`_checkCompaction` 和 `_omitRecoveryAttempt` 对应 Hoshi 的 `internal/store/pi_compaction.go` 及各入口。比较重试次数、会话投影、失败后的下一次请求和忙碌状态。当前终端会提示阈值压缩失败。Web 的请求前或结束阶段会将该失败返回给客户端，Pi 通过 compaction 事件报告。
- `packages/ai/src/api/transform-messages.ts` 和 `packages/ai/src/utils/transcript.ts` 对应 Hoshi 的 `internal/chat/pi_context.go`。逐 provider 检查带签名的 thinking、模型切换、工具调用 ID 及原位 system 更新。

## 文件操作差异清单

本轮沿用并复核 Go glob fallback 的 brace 展开、smart-case 和末尾 `/**` 语义；无 `fd` 的目录结果测试通过。find 回退使用 Go walker，仍与 Pi 的 fd 枚举顺序、ignore 规则边界和无 `fd` 安装/下载流程有差异。grep 原生路径通过 `rg --json` 读取路径和上下文，Go fallback 保留最后一个允许匹配项的上下文尾窗、按 UTF-16 单元截断长行，并将常用 `\\d`、`\\w`、`\\s` 简写转换为 Unicode 类。Go fallback 仍使用 Go RE2，Pi 使用 ripgrep Rust regex；方言边缘、错误文字、编码和不可读文件边界尚未完全对齐。本轮 Linux 全量 Go 测试通过；Windows/macOS 构建、race、vet 和 Pi CLI 文件工具对照尚未运行。

对照基准为 Pi `packages/coding-agent/src/core/tools/{read,write,edit,grep,find,ls}.ts`、`settings-manager.ts` 中的 `DEFAULT_TOOL_NAMES`，以及 Hoshi `cmd/hoshi/tools.go`、`full_tools.go`、`authorization.go`。本表记录实际行为差异，不把“都能读/写/搜索”当成兼容。

| 操作 | Pi 行为 | Hoshi 当前行为 | 对齐工作 |
| --- | --- | --- | --- |
| 默认工具集 | Pi 默认 `read/bash/edit/write`，支持 `+name`、`-name`，名称可以由扩展提供。 | Pi 设置的字段和合并规则兼容，未知扩展工具名保留。Hoshi 始终先应用自己的 harness 权限上限，readonly 模式只会暴露本地只读工具，`defaultTools` 不会隐式启用写入或 shell。 | 完全兼容 Pi 扩展工具运行时需先实现对应扩展。 |
| 路径 | 相对 cwd 解析，支持 `~`、`@`、`file://`、Unicode 空格规范化、绝对路径。 | 已支持 cwd、`~`、`@`、`file://` 和 Unicode 空格。Hoshi `readOutside=false` 时阻止越界路径与越界符号链接。 | macOS NFD、截图 AM/PM 窄空格与弯引号候选路径已有回退，但没有覆盖 Pi 在 macOS 的所有文件系统别名情况。 |
| `read` | 默认 2000 行或 50 KiB，按字节/行截断，无行号；支持 JPG、PNG、GIF、WebP、BMP，并使用模型 resize profile，缺省 2000×2000 和 4.5 MiB base64 payload。缩放失败与格式转换失败有不同提示。禁用自动缩放时只规范化格式，不应用缩放尺寸/体积预算。 | 默认 2000 行或 50 KiB，流式读取文本并提示续读；按内容签名识别 JPEG、PNG、GIF、WebP、BMP。支持 `images.autoResize`、`images.blockImages`，文本模型的图片仍保存在 session 并在请求中替换为 Pi 占位文本。从 Pi `models.json` 合并所选 provider/model 的 resize profile；区分读取、格式转换、缩放失败并显示原始/显示尺寸。禁用自动缩放时保留 Hoshi 硬字节/像素上限。 | 模型 profile、缺省边长和 base64 预算已接入；Hoshi 上限仍会收紧 profile。重采样核和候选格式/质量顺序按 Pi 策略实现，但 Go 编解码字节与 Photon 不同。已满足边界的图片原样传递；含 EXIF 旋转信息时 Hoshi 会重新编码，保证图像方向正确。负数/小数范围、超长首行和 UTF-8 替换解码仍需 Pi CLI fixture 对照。 |
| `ls` | 默认 500 条或 50 KiB，包含点文件，按不区分大小写排序；stat 判断目录后缀并跳过 stat 失败的项。 | 默认 500 条或 50 KiB，包含点文件；采用 Unicode 不区分大小写排序，stat 判断目录后缀并跳过失败项。结果带 Hoshi 截断提示并保留路径检查。 | Unicode locale 排序与 Pi ICU locale 的细节、提示文本格式仍可能不同。 |
| `find` | 默认 1000 个结果或 50 KiB；优先 fd，包含隐藏文件并遵循 git ignore；支持 smart-case、brace glob 和 Windows 路径模式。没有 fd 时尝试 Pi 的 ensure/download 流程，失败则报错。 | 默认优先 fd，缺少时改用 Go walker；包含目录结果，支持 smart-case、brace glob、点文件和 Hoshi 的路径检查。Windows 路径 pattern 使用 fd 列举后按相对路径匹配。 | Go walker 结果会排序，fd 路径沿用 fd 枚举次序；ignore 边界和缺少 fd 时的行为仍不同。Hoshi 不自动下载可执行文件。Windows 交叉构建通过，未实机运行。 |
| `grep` | 默认 100 个匹配或 50 KiB；行上限 500 字符；支持 `ignoreCase/literal/glob/context`；使用 `rg --no-config --json` 处理路径及上下文事件。 | 默认 100 个匹配或 50 KiB；行上限 500 字符，支持同名字段。rg 使用 JSON 事件；无 rg 时 Go fallback 保留最后允许匹配项的 context 尾窗，并把 `\\d`、`\\w`、`\\s` 常用简写转为 Unicode 类。 | 原生 rg 最接近 Pi。fallback 仍以 Go RE2 实现；look-around/backreference 都拒绝，但其余方言边缘、错误文本、不可读文件与编码边界仍不同。 |
| `write` | 创建父目录并覆盖 UTF-8 文件；成功文本为 `Successfully wrote to {path}`，无 details。 | 创建父目录并覆盖；串行化，成功文本和无 details 与 Pi 一致。差异预览只供终端渲染，不进入模型工具结果。越界路径需授权。 | 符号链接处理、取消边界和审批方式仍不同。 |
| `edit` | 精确替换并支持 fuzzy 匹配；接受 `edits[]`、单对象、JSON 字符串及旧式单次参数；保留 BOM 和未修改区域换行。成功文本包含替换数量与路径，展示 diff 放在 `toolResult.details.diff`，标准 patch 在 `details.patch`，并带 `firstChangedLine`。错误文案包含路径、索引、重复或重叠原因。 | 接受 Pi 参数形式，保留 BOM 与未修改行的 CRLF/LF；重复匹配按 Pi 的 fuzzy 归一化和非重叠计数；对不同 edit 的重叠拒绝并返回对应索引。成功文本、details 字段和终端预览已对齐基础场景。 | Hoshi 的差异算法是有界行窗口的 LCS，复杂/重复行的 hunks 可能不同于 Pi jsdiff。不可写文件、损坏 Unicode 和部分错误文本仍有差异；尚未用 Pi CLI 对照多 hunk 与末尾无换行案例。 |
| 删除 | 无内置 delete tool，通常通过 `bash` 完成。 | 无独立 delete，由 `bash` 执行；full 模式直接运行，与 Pi 一样不逐条请求 shell 授权。 | shell 运行方式已对齐；Hoshi 仍保留默认 readonly 和工作区外 `write/edit` 授权。 |

Hoshi 默认 readonly、路径约束和授权是明确的安全设计。Pi 配置用于共享其字段结构和可移植偏好，不得改变这些安全上限。Hoshi `full` 的审批不是 OS 沙箱。

兼容性验收以两边实际收到的 provider 请求、发出的事件和持久化的会话树为准。当前仍有未完成项。

## 本轮验收

- 最终构建通过 54 项终端 PTY 回归，覆盖忙碌时 Enter 和 Alt+Enter 的实际送达顺序、阅读模式和退出后的终端恢复。
- 模拟 provider 验证 Web 首次及二次超限、Anthropic 签名回放与模型切换、结束压缩时到达的 steering、工具批次顺序，以及全局与项目设置的逐模型字段继承。
- 本轮文件 harness 验收：`go test ./... -count=1`、`go test -race ./cmd/hoshi ./internal/images ./internal/store`、`go vet ./...`、Windows amd64/macOS arm64 交叉构建及 `git diff --check` 均通过。单测覆盖 Pi 模型图片 resize profile、BMP 转换、缩放失败、关闭自动缩放时的硬上限、无 `fd` glob、grep context 尾窗与 Unicode 简写、write/edit 成功结果及多 hunk patch。**本轮未重新执行 Pi CLI 互操作**；Photon 编码、复杂 edit 输出以及 grep/find 边缘行为仍需隔离 Pi CLI 对照。

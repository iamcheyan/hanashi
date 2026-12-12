# Hoshi Session 内核：Pi v3 兼容标准

## 决策

Hoshi 的原生会话内核采用 Pi Coding Agent 的 session v3 JSONL 格式及树状语义。Pi session 是 Hoshi 可直接打开和继续的原生会话；新建 Hoshi session 也直接写入同一格式。禁止以 Hoshi `Turn`/`state.json`/`turns.jsonl` 作为新会话的规范存储，也禁止在读 Pi 时先转换成 Hoshi 回合再继续。

旧 Hoshi session 不迁移、不兼容读取。升级后的 Hoshi 忽略原 `hoshi`/`hoshi-openai-*` 回合目录；不删除这些目录，用户可自行备份/清理。设置、模型偏好及其他非会话状态不因此改变。

## 规范来源

以本机 Pi 源码为行为规范：

- `/home/tetsuya/development/pi-mono/packages/coding-agent/src/core/session-manager.ts`
- Pi session 格式文档：Pi 安装包 `docs/session-format.md`
- Pi 消息类型：Pi 安装包 `docs/message-types.md`

落地时记录 Pi 的上游版本和对应源码 commit；升级 Pi 格式或语义前先比较版本差异，不可只依据示例 JSON 猜测。

## 文件与兼容要求

- UTF-8 JSONL；首行为 `{type:"session", version:3, id, timestamp, cwd, parentSession?}`。
- 后续 entry 使用稳定 ID、`parentId`（根为 `null`）和 ISO 时间戳，形成有向树；原 entry append-only，不因分支而改写。
- Pi 的默认目录规则按 cwd 编码到 `~/.pi/agent/sessions/--<cwd>--/`；支持 Pi 自定义 sessionDir 配置与环境变量。目录根设置按 Pi 配置优先级解析。
- Hoshi 创建的 session 必须能被 Pi v3 直接打开、resume、fork；Pi 创建的 session 必须由 Hoshi 直接打开、resume、fork。交叉应用不得需要导入/转换命令。
- 写入使用限制权限、原子创建/追加与并发锁；源 session fork 时只读复制 active branch，新的 header 设置新 ID、目标 cwd 和 `parentSession`，不修改源文件。

## SessionManager 行为

实现一套单一的 Pi 语义核心，供 TUI、非交互命令和 Web 会话入口共用：

1. 完整读取、索引并保留未知 entry；坏行/超限/重复 ID/无效父链不能导致静默覆盖源文件。
2. 维护 `leafId`；append 以当前 leaf 为父，branch 仅移动 leaf；tree 浏览可选择任意 entry 并从其后继续，保留旧分支。
3. `buildSessionContext` 沿 leaf 到 root 构建活动路径；支持 system/user/assistant/toolResult/custom 消息、图片/文本块、thinking、工具调用、model_change、thinking_level_change、usage、compaction、branch_summary、custom_message、context_edit、label 和 session_info。
4. compaction 依 Pi 的 `firstKeptEntryId` 规则恢复上下文；context edits 为 append-only 且只对当前分支生效。
5. 模型与 thinking 配置从活动路径恢复；每条 message 保留 provider/model/API、usage、stopReason、时间戳及 provider 元数据，不能将不同消息压成一条 user/assistant Turn。
6. `fork`/`clone` 生成独立 JSONL 文件和新 ID，记录 parentSession；原文件逐字节不变。树分支与新文件 fork 是不同操作。
7. Pi `/resume` 读取到 session 时直接使用同一 manager，不构造第二种 in-memory session 格式。

## Hoshi 专有功能

Pi 标准 entry 是互操作基线。Hoshi 可用合法 `custom`/`custom_message` entry 保存产品专有数据，但不能改变 Pi 标准 entry 的解释。对话上下文里需要给 Pi 识别的 tool call/result，必须写成 Pi `AgentMessage` 兼容角色和字段。Hoshi 当前没有对应的 Pi 工具时保留原始 entry，显示为只读内容，不执行历史调用。

图片按 Pi `ImageContent` 的 `data`（base64）及 `mimeType` 写入消息；恢复时解码并验证格式/尺寸，再交给当前 backend。不能加载的图片必须明确报错，不能悄悄丢掉。

## 旧数据与迁移

- 旧 Hoshi `state.json` / `turns.jsonl` 目录不再枚举为会话，不导入为 Pi entry。
- 不删除、不覆盖旧目录；避免误删用户唯一历史。
- 更新文档说明旧 session 不可由新版本恢复。用户若需要留档，可用旧版 Hoshi 导出纯文本。
- Pi v1/v2 文件的升级行为须按 Pi `migrateToCurrentVersion` 定义实现并有 fixture 测试；读-only 检查阶段不迁移原文件，只有明确以可写 manager 打开并成功验证后才执行迁移。

## 实施顺序与验收门槛

1. 建立 `internal/session` 的 Pi v3 entry codec、tree index、leaf/branch、compaction projection、fork 与默认路径。
2. 使用 Pi session-format fixtures 覆盖全部 entry 类别、branch、compaction、context_edit、图片及多轮 tool call；unknown entry round-trip 无损。
3. 让 Hoshi 新建、resume、fork 和 `/resume` 原生使用 `internal/session`；旧 Hoshi `Turn` store 不再用作 conversation history。偏好设置仍由现有设置 Store 管理。
4. 改造 backend request adapter：根据 Pi `AgentMessage` 转成各 provider wire message，结束后把 user、assistant（含 toolCall）、toolResult、usage 等逐条 append；错误/中断按 Pi stopReason 记录。
5. 真实互操作验收：Hoshi 新建并对话 → Pi 直接 resume；Pi 新建含图片和工具调用的 session → Hoshi 原样 resume 并继续；两端从旧 entry branch/fork；确认源文件只读和 session parent 信息正确。
6. 运行 Go 全量测试、race、vet、Linux/macOS/Windows 构建与 PTY 恢复流程。上述互操作用例未通过前不能宣称“内核已与 Pi 一致”。

## 当前实现与验收

终端、非交互和 Web 已接入同一 Pi v3 SessionManager。旧 Turn 类型仍用于界面投影及旧测试。Hoshi 新会话默认保存在 Pi 的 ~/.pi/agent/sessions/--<cwd>--/ 项目目录，目录覆盖顺序与 Pi 一致。继续外部 Pi 会话会新建带 parentSession 的 fork。

Pi CLI 1.4.0 与 Hoshi 经本地模拟 provider 实测双向文本续接、Pi 的 PNG 及工具历史由 Hoshi 续接、Pi 重开 Hoshi 的 fork、Pi 回放 Hoshi 保存的 PNG。已核对 fork 的 cwd、来源路径及 Pi 源文件哈希。目录优先级、完整树复制、并发写入及 provider 回放的剩余差异见 [Harness 对齐清单](pi-harness-compatibility.md)。

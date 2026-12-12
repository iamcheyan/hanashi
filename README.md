# hoshi · Go 版

适用于 Linux、macOS 和 Windows 的终端模型聊天工具。启动后直接进入输入框，状态栏显示当前模型。交互回复随生成流式渲染 Markdown，完成后在终端滚动记录中保留完整回复。历史保留原始 Markdown，/show 用同样的排版重放。设置 NO_COLOR=1 可关闭颜色。重定向输出或使用 TERM=dumb 时，直接流式输出原始文本。

输入框下方第一行显示当前目录与 Git 分支。第二行左侧显示会话用量，CH 是最近一次请求的缓存命中率，右侧显示当前渠道和模型。上下文以“占比/窗口”显示，未知值显示为 ?。自定义模型可以在对应的 TOML 模型表中填写 context_window = 524288，数值应取服务实际启用的窗口。

**Bedrock 费用**　输入框下方显示会话累计美元金额、输入 ↑、输出 ↓ 和缓存读写 R/W。有缓存命中时显示最近请求的命中比例，已知模型窗口时显示最近请求的上下文占比。用量取自 Bedrock 响应。计价沿用 Pi 的算法：先用普通输入、缓存读和缓存写之和选择长上下文价格档，再分别乘以各项单价。1 小时写入从普通写入中扣除，按该档输入价的两倍计费。内置 models.dev 价目按完整模型或推理配置 ID 匹配。区域、服务等级、协议折扣和税费会影响 AWS 实际账单。

在模型的 TOML 配置中可用 `input_per_million` 和 `output_per_million` 覆盖价格（美元/百万 token），并按需填写 `cache_read_per_million`、`cache_write_per_million` 和 `cache_write_1h_per_million`。使用自定义价时，实际用到的每个计费项都需要对应单价。每轮费用随历史保存；缺少价格、用量或历史费用记录时显示 `?`，`/tokens` 可看已计价小计和未知次数。维护价目表时，从 [models.dev v2](https://models.dev/experimental/v2.0/api.json) 下载 JSON，再运行 `python3 scripts/update-bedrock-prices.py <下载文件>`。


## 会话界面

输入 `/` 会在输入框下方显示命令补全。方向键选择，Tab 填入，Enter 执行，Esc 关闭补全。`/session` 显示当前会话信息，`/resume` 搜索并恢复历史会话。回复完成后，正文下方显示耗时。后端提供用量时，还会显示输入（↑）、输出（↓）、平均速度和本次预估费用。/tokens 可展开累计用量。

### 阅读模式

在 `/plugins` 插件页用空格勾选“阅读模式”，回车应用后确认下载启用；再次取消勾选可停用。空闲输入时按 Esc 打开当前会话的只读浏览界面；模型生成期间按 `v` 浏览，按 Esc 或 Ctrl+C 中断生成。`h/l` 左右移动，`j/k` 向下或向上翻页，方向键可逐行移动，`g/G` 跳到会话首尾。按 Esc、`q` 或 `A` 返回草稿原来的位置。完整按键见 [Vim 会话浏览手册](https://hoshi.iamcheyan.com/vim.html)。

## HX90 实测 · Qwen4

HX90 上的 Hoshi 与 Pi 1.4.0 调用同一台 MacBook M1 Max 上的 mlx-community/Qwen4-35B-A3B-6bit。每类任务各运行三次，轮换客户端顺序。两边使用同样的系统指令和用户提示，关闭思考、工具及历史，将输出上限设为 8192 token。

表中按 Hoshi / Pi 排列，数值为三轮中位数。

| 任务 | 输入 token | 输出 token | 总耗时（秒） | 端到端输出 token/s |
| --- | ---: | ---: | ---: | ---: |
| 日常对话 | 57 / 75 | 69 / 75 | 1.72 / 2.15 | 39.46 / 34.86 |
| 解释文档 | 84 / 102 | 127 / 167 | 2.37 / 3.58 | 55.59 / 45.62 |
| 解释代码 | 92 / 110 | 212 / 303 | 3.54 / 4.54 | 61.70 / 66.70 |

这组测试中，Hoshi 每次少用 18 个输入 token，三类任务的总耗时中位数都较短。答复长度也有差异，解释代码时 Pi 的端到端输出速度更高。端到端速度按每次请求的输出 token 数除以整个命令的运行时间计算，包含进程启动及网络耗时。首 token 延迟未做对比。

<details>
<summary>复现提示词与客户端设置</summary>

系统指令：Answer in Chinese. Use at most five lines. Use the supplied context and do not call tools.

- 日常对话：用两句话解释为什么夜空是黑的。
- 解释文档：用三条要点解释这段手册：服务只监听 127.0.0.1，Tailscale Serve 提供仅限 tailnet 的 HTTPS 访问。
- 解释代码：解释这个 Go 函数是否会修改调用者切片的长度或底层数组，并给出隔离底层数组的最小改法。func add(s []int, v int) []int { return append(s, v) }

这次测速使用的是当时的构建和参数。Hoshi 使用 --prompt --no-history --thinking off --max-input-tokens 6000 --max-output-tokens 8192，6000 的输入预算低于这一构建注册读文件工具的门槛。Pi 使用 --print --mode json --no-session --no-tools --no-extensions --no-mcp --no-skills --no-prompt-templates --no-context-files --offline --thinking off，模型配置的 maxTokens 为 8192。

</details>

## 等待回复

在交互终端发送消息后，等待正文约 120 毫秒会出现「正在生成回答…」动画。首段非空白正文到达时，动画清除，原地切换为 Markdown 预览。使用 `--stream=false` 时，动画持续到完整回答返回。等待期间可按 Ctrl+C 中断，出错或中断时会清除动画。

`NO_COLOR=1` 下仍会显示动画。重定向输出或使用 `TERM=dumb` 时直接输出普通文本。后端提供用量时，回复末尾显示整次请求的平均输出速度，其中包含等待首段正文的时间。

## 安装与升级

从 [GitHub Releases](https://github.com/iamcheyan/hoshi/releases/latest) 下载与你的系统和架构匹配的二进制，以及 `SHA256SUMS`。当前发布 Linux、Windows、macOS 的 amd64 和 arm64 构建。在下载目录中先验证文件，再安装到用户目录，例如：

从 v0.0.44 或更早的版本升级时，先通过 [v0.0.45](https://github.com/iamcheyan/hoshi/releases/tag/v0.0.45) 安装 Hoshi，再运行 hoshi update。v0.0.45 是旧资产名到 Hoshi 资产名的过渡版本。

```bash
asset=hoshi-linux-amd64 # 按系统选择 hoshi-{linux,windows,darwin}-{amd64,arm64}[.exe]
awk -v f="$asset" '$2 == f { print }' SHA256SUMS | sha256sum --check - &&
  install -D -m 755 "$asset" "$HOME/.local/bin/hoshi"
hoshi --version
hoshi update
```

确保 `~/.local/bin` 在 `PATH` 中。`update` 在 Linux、macOS 和 Windows 的 amd64/arm64 上仅于主动运行时联网，从本仓库最新正式 Release 选择当前平台架构，校验 SHA-256 与 ELF、Mach-O 或 PE 格式后替换当前 Go 可执行文件。Windows 会在当前进程退出后由隐藏 helper 完成替换。不要用它更新 Python 版或包管理器托管的文件；首次迁移时请先安装上述 Go 二进制。

交互会话中也可输入 `/update`：先检查当前平台和最新稳定版，发现新版本后询问是否下载安装；当前已是最新时只显示版本信息，不会修改文件。不支持自更新的平台会直接提示，不会尝试下载。

从源码构建：

```bash
git clone -b main https://github.com/iamcheyan/hoshi.git
cd hoshi
go test ./...
go build -o ./dist/hoshi ./cmd/hoshi
```

## 使用

脚本中可使用 --prompt（简写 -p）发送单条消息并退出，也可使用 --stdin - 从标准输入读取完整消息。标准输入为管道时会自动进入单次模式，同时提供 --prompt 和 --stdin - 时会用换行拼接。非交互模式要求已配置模型，不会打开交互式模型菜单，输入上限为 16 MiB，请求失败时返回非零状态码。

示例：hoshi --provider openai --model qwen2.5:1.5b --prompt "解释这段日志"。也可用 cat source.go | hoshi --provider openai --model qwen2.5:1.5b --stdin - 将文件作为消息发送。

### 启动时打开会话

~~~bash
hoshi -c                                 # 继续最近的会话
hoshi -r                                 # 打开可搜索的会话选择器
hoshi --session 9f42c8                   # 用 ID 或唯一前缀直接打开
hoshi --fork 9f42c8 --name "另一个思路"  # 复制会话并独立继续
hoshi --name "读书笔记" @notes.md "概括第三章"
hoshi --session 9f42c8 --print "接着解释上一个问题"
hoshi --list-models qwen
hoshi --export 9f42c8 notes.html
~~~

- 用 /history 查看会话 ID。恢复会话时，可用 --model 指定本次使用的模型。
- 可在启动时提供一条或多条消息，Hoshi 会依次发送。有终端时回答后进入交互界面。用 --print 只输出回答，错误写入标准错误。原有的 -p TEXT 和 --prompt TEXT 继续可用。用 -- 传入以连字符开头的消息。
- @文件 会附到第一条消息，支持 UTF-8 文本、PNG 和 JPEG。
- --session-id 接受完整的 32 位小写十六进制 ID，存在时恢复，缺少时以该 ID 创建。默认会话目录遵循 Pi 的项目编码路径规则，可用 --session-dir 覆盖。--no-session 在内存中运行一次会话，设置与模型偏好仍可保存。
- --system-prompt TEXT 覆盖本次基础系统提示，可多次用 --append-system-prompt 追加文字或文件内容。--export 接受 Hoshi 会话 ID 或 Pi JSONL 路径，默认导出 HTML，也可指定 .md 路径。

交互会话的首条成功消息会自动成为会话标题，手动命名的会话不会被覆盖。发送前显示输入 Token 估算及因预算限制省略的历史轮数。请求失败或被中断后，完整文字和图片附件会保留在输入草稿中，可编辑后重试。输入 /editor 可用 VISUAL（优先）或 EDITOR 编写长消息，编辑内容会载入输入框，确认后再按 Enter 发送。

Bedrock 仍是默认后端。已有 AWS 配置时，例如：

```bash
aws sso login --profile work-sso
hoshi --profile work-sso --region us-east-1 --model amazon.nova-lite-v1:0
```

如果提示 `AWS profile not found`，可用 `aws configure list-profiles` 核对名称，并用 `--profile <名称>` 明确选择。未明确设置时，若 `AWS_DEFAULT_PROFILE` 和 `AWS_PROFILE` 同时存在，普通 profile 选择沿用 Python 版的优先级，先取 `AWS_DEFAULT_PROFILE`。显式指定的 profile 不存在时会报错，不会回退到其他 profile。

首次打开且尚未设置模型时，hoshi 会引导选择。如果已经启动本机 Ollama，可在提示中选择 Ollama，也可以随时打开模型菜单：

```bash
hoshi model --provider openai
```

菜单会自动读取本机 Ollama（localhost:11434）当前已安装的模型，并以「Ollama」标记显示。已下载模型可直接选择，即使当前正在使用 Bedrock 或其他渠道。跨渠道选择 Ollama 模型会创建本机 Ollama 的新会话，并记住连接和所选模型。本机 Ollama 未启动或没有已安装模型时，自动发现不会增加额外选项。当前使用本机 Ollama 时，菜单还提供 Qwen 4B 和 1.5B 的下载选项。用方向键和 Enter 选择「下载并设为当前模型」或「仅下载」。下载期间显示进度，可用 Ctrl+C 取消。成功选择后才保存当前模型。要在菜单中加入其他 Ollama 标签，可用 `hoshi model --provider openai --model <标签>`。聊天内用 `/model` 打开同一个菜单。

已知模型 ID 时，也可以直接进入聊天：

```bash
hoshi --provider openai --model qwen2.5:1.5b
```

### 本地网页聊天

网页聊天内置在主程序中，不需要安装插件。已有模型配置时，运行 `hoshi --web` 会在 `http://127.0.0.1:8765` 启动本机网页聊天。界面默认沿用 Hoshi 的语言设置，支持中文、英文和日文。网页会话侧栏可折叠，默认过滤未命名对话；支持按 Enter 发送、Ctrl+Enter 换行，生成期间会逐段显示回复并渲染 Markdown。网页显示当前模型和输入/输出 Token 数，可切换到本机 Ollama 中已安装的模型。支持上传 PNG/JPEG 图片和 UTF-8 文本文件（单个文件最大 16 MiB）。网页请求只发送聊天内容，不启用工作区工具、XERJ 或联网搜索。按 Ctrl+C 停止服务。

需要时可用 `--web-addr 127.0.0.1:9000` 更换端口。服务只允许绑定 `localhost` 或回环 IP，并要求启用会话历史。

默认连接 `http://localhost:11434/v1/chat/completions`。其他地址可用 `--endpoint` 指定完整 URL；仅回环地址允许 HTTP。已登记的云端供应商会从进程环境读取 API Key。供应商自动发现、环境变量和协议说明见下文。只返回非流式 JSON 的服务可在配置中设置 `[openai]` 的 `stream = false`。

[Pi 兼容 JSON 配置示例](settings.example.json)可复制到 `~/.pi/agent/settings.json`，项目配置放在 `.pi/settings.json`。Pi 格式文件可共用，Hoshi 会应用已支持的字段；Hoshi 专属选项放在顶层 `hoshi` 对象下。配置层级和未支持字段的行为见[配置说明](docs/configuration.md)。旧版 `~/.config/hoshi/config.toml` 仍可读取。非会话状态默认保存在 `~/.local/state/hoshi`。新会话使用 Pi v3 JSONL，并保存在 Pi 默认项目会话目录。旧版 Hoshi 回合会话停止读取，原目录保留。--no-history 同时跳过会话历史与上次选择偏好。

| 操作 | 命令或按键 |
|---|---|
| 打开命令菜单 | 输入 `/` 或 `/help` 后按 Enter |
| 发送 / 换行 / 中断 | Enter / Esc 后按 Enter / Ctrl+C |
| 查看或切换模型 | `/model`（↑↓ + Enter 选择）、`/model <ID 或别名>` |
| 查看或切换模型推理 | `/think`、`/think on`、`/think off`、`/think auto` |
| 省 Token 回答 | `/style brief`，要求模型优先给结论、保留必要细节并尽快结束 |
| 回答风格 | `/style`、`/style brief`、`/style normal`、`/style detailed`、`/style chat-only`（也可用 `--style`） |
| 配色主题 | `/theme [default|blue]`，或 `--theme blue`；默认沿用原配色，blue 参考 Vim 内置 blue |
| 全屏界面 | 交互模式默认整屏（顶部栏 + 正文区 + 输入区 + 状态栏），背景随主题铺满；`--no-fullscreen` 或 `ui.fullscreen=false` 回到旧模式 |
| 纯聊天与工具边界 | `/harness chat|readonly|full`（默认 readonly；full 可写文件和执行 shell，不是沙箱）；`--no-tools` 禁用工具，`--no-read-outside` 限制只读工具在工作区 |
| XERJ | 在设置中选择开启、关闭并保留数据，或关闭并清除数据 |
| 联网搜索 | 配置 `[search]` 或设置 `TAVILY_API_KEY` / `BRAVE_API_KEY` 后自动启用 |
| 检查并在线更新 | `/update`（检查最新稳定版，确认后下载并替换当前二进制） |
| 粘贴剪贴板图片 | Ctrl+G（Wayland/X11；Windows 剪贴板需 WSL interop）；本地诊断 `hoshi --check-clipboard` |
| 删除指定待发图片或文本块 | 对占位符用 Backspace 或 Delete |
| 多行或长文本粘贴 | 终端普通粘贴；超过 10 行或 1000 字符会折叠 |
| 展开粘贴文本继续编辑 | 光标放在文本块前或后，按 Ctrl+X 再 Ctrl+E |
| 图片文件、列表或移除 | `/image <路径>`、`/image list`、`/image drop [序号或 all]` |
| 会话记忆 | `/new`、`/history [关键词]`、`/session`（查看信息）、`/resume [ID]`（搜索并恢复）、`/name [名称]`、`/show`、`/rename`、`/delete`（会二次确认）、`/export` |
| 导出会话 | `/export` 在当前目录生成独立 HTML，可离线搜索会话、复制代码和切换亮暗主题 |
| 编辑快捷键 | `/hotkeys` 查看完整分组。Alt+B/F 按词移动，Ctrl+W / Alt+D 剪切词，Ctrl+U/K 剪切到行首/尾，Ctrl+Y 粘回 |
| 复制回答 | `/copy` 将最近一条回答复制到系统剪贴板（Linux 使用 wl-copy 或 xclip，macOS 使用 pbcopy，Windows 使用 clip.exe） |
| 输入历史 | ↑ / ↓ 只翻历史提问，Ctrl+R 可搜索提问和本次会话中执行的命令 |
| 用量与上下文 | `/tokens` 查看实际用量，`/clear` 只清空发送上下文 |
| 界面语言 | `/lang zh`、`/lang en`、`/lang ja`，也可用 `--lang` |

模型、推理、语言和个性化模式的命令不带参数时打开选项菜单。/settings 汇总这些设置。/new 立即新建会话，/name 设置当前会话名称，/session 直接显示当前会话统计。/resume 显示可搜索的历史列表，支持模糊词、双引号短语和 re: 正则，Enter 恢复全部对话、模型、上下文起点与输入历史。用方向键和 Enter 选择，Esc 退出菜单，Ctrl+C 取消文字输入。查看配置和用量等命令直接显示结果。熟悉命令后可以继续直接输入参数，例如 `/lang en` 或 `/new 项目讨论`。

### 自动识别云端供应商

首次引导和每次打开模型菜单（聊天内 /model，或 hoshi model）都会检查进程环境中的凭据。已配置的供应商会显示名称和模型列表。多个云端列表并行查询，共用 5 秒超时。列表获取失败或为空时显示「列表不可用，建议 ID」，可选择后用 /model <ID> 改为账号实际支持的模型。

| 供应商 | API Key 环境变量 | 自定义 API 基址环境变量 |
|---|---|---|
| Anthropic | ANTHROPIC_API_KEY | ANTHROPIC_BASE_URL |
| OpenAI | OPENAI_API_KEY | OPENAI_BASE_URL |
| Gemini | GEMINI_API_KEY | GEMINI_BASE_URL |
| DeepSeek | DEEPSEEK_API_KEY | DEEPSEEK_BASE_URL |
| OpenRouter | OPENROUTER_API_KEY | OPENROUTER_BASE_URL |
| Groq | GROQ_API_KEY | GROQ_BASE_URL |
| Mistral | MISTRAL_API_KEY | MISTRAL_BASE_URL |
| xAI | XAI_API_KEY | XAI_BASE_URL |
| Moonshot | MOONSHOT_API_KEY | MOONSHOT_BASE_URL |
| Together | TOGETHER_API_KEY | TOGETHER_BASE_URL |
| Fireworks | FIREWORKS_API_KEY | FIREWORKS_BASE_URL |
| Cerebras | CEREBRAS_API_KEY | CEREBRAS_BASE_URL |
| NVIDIA | NVIDIA_API_KEY | NVIDIA_BASE_URL |
| SiliconFlow | SILICONFLOW_API_KEY | SILICONFLOW_BASE_URL |
| DashScope | DASHSCOPE_API_KEY | DASHSCOPE_BASE_URL |
| Z.AI | ZAI_API_KEY | ZAI_BASE_URL |

先通过 shell 的 export 或 direnv 将相应变量提供给 hoshi，再打开模型菜单。保存在 ~/.env 的变量需要先由启动环境加载。基址保留服务要求的版本路径，例如 https://api.openai.com/v1；也接受完整 /chat/completions 地址。Moonshot 默认国际站，DashScope 默认中国站，可通过对应基址变量选择其他区域。HTTP 仅允许回环地址。

选择其他渠道的模型后会新建对应端点的会话，保存连接和模型选择。API Key 只用于该供应商登记的完整端点的请求鉴权，保存在进程内存中。重新启动时重新读取环境。多个供应商配置相同完整端点时，仅显示登记顺序中首个有凭据的渠道，上表即优先顺序。为各渠道使用独立端点可分别选择。

Anthropic 使用原生 Messages API、x-api-key 鉴权和分页模型列表，支持文本、PNG/JPEG、流式与非流式回复。其余登记渠道使用 OpenAI 兼容接口和 Bearer 鉴权。所有这些渠道在内部统一使用 provider=openai，AWS Bedrock 继续使用已有 AWS 凭据链，Ollama 继续自动发现本机模型。

模型服务决定上下文和输出容量。Anthropic Messages API 要求填写 max_tokens，Hoshi 查询模型元数据并使用服务公布的最大值。旧版 max_input_tokens 和 max_output_tokens 配置及同名 CLI 参数继续接受，现已停止参与请求。兼容云端的 /think off 使用模型默认推理行为并过滤回复中的推理标记，/think on 仍要求模型支持 reasoning_effort=low。Anthropic 显式 /think on 暂未支持，可用 /think auto 或 /think off。各服务的图片能力、推理参数和可用模型由实际账号决定。

识别依据是环境变量名称和登记端点。任意裸 Token、订阅账号 OAuth、AWS 以外的云平台凭据链仍需各自适配。自动发现覆盖凭据存在性与模型目录查询，实际发送时由服务验证授权。

实现参考 Pi 的环境凭据映射、可用模型过滤，以及 Go 项目 Mister Morph 的供应商协议适配。上游源码可查看 packages/ai/src/env-api-keys.ts、packages/coding-agent/src/core/model-registry.ts，以及 providers/uniai/client.go、internal/agentsettings/llm.go。[Pi 源码](https://github.com/badlogic/pi-mono) · [Mister Morph 源码](https://github.com/quailyquaily/mistermorph)

### 记住最后的设置

正常启动时会记住显式传入的后端、端点、AWS Region/Profile、推理模式、Token 上限、兼容后端超时和流式输出、工具开关、回答风格，以及是否保存图片。`/think off`、`/model` 和 `/lang` 的选择立即保存，不必先发送消息；重新启动会继续使用最后的选择。

运行时选择优先于 Pi JSON 默认值；项目 JSON 覆盖用户 JSON，命令行参数覆盖配置。上次保存的模型选择仅在未设置 Pi `defaultModel` 时作为回退。语言与其他运行偏好保存在本机状态目录。Hoshi 专属的图片缩放、系统提示词和模型价格写在 JSON 的 `hoshi` 对象中，不复制聊天内容或云端凭证。

运行偏好位于状态目录的 `runtime-preferences.json`（默认 `~/.local/state/hoshi/runtime-preferences.json`），权限为 `0600`；不会改写配置文件。删除这个文件即可恢复为 TOML/默认设置，模型和语言仍使用各自的旧偏好文件。`--help`、`--version`、`--current-model`、`--check-clipboard` 和 `update` 不会保存本次选项。

`--no-history` 或 `[history] enabled = false` 仍是临时模式，不加载或保存这些偏好，也不会覆盖旧选择。可以用 `--stream=false` / `--stream=true` 切换并记住兼容后端是否流式输出，用 `--save-images=false` / `--save-images=true` 切换并记住图片保存开关；`--no-save-images` 等同于关闭图片保存。历史开关本身不自动记忆，以免一次临时会话永久关闭保存。

只在发送时才请求模型。关闭工具时不发送工作区工具提示词。支持图片的后端会接收活动上下文中的历史图片。已知模型窗口的使用量达到阈值时，Hoshi 可自动压缩会话上下文。OpenAI 兼容、Anthropic 和 Bedrock 后端默认提供只读工作区工具（`ls`、`find`、`grep`、`read`）。`/harness chat` 或 `--no-tools` 切换为纯聊天；`/harness full` 显式启用写入、编辑和 shell，直接以当前用户权限执行，并非沙箱。工作区内写入免确认，工作区外写入需逐次确认；只读 shell 命令直接执行，删除、修改、联网及未知命令逐次确认。Hoshi 发送从当前上下文起点开始的完整对话。模型服务没有返回用量时显示未知。Windows 剪贴板需在有 Windows Terminal + WSL2 的机器上验收。

### Intel NPU

用 `[chat] provider = "npu"` 和 `[npu]` 指定本机 OpenVINO GenAI 模型目录和 Python 环境。适用于带 Intel NPU 的 x86-64 Windows 和 Linux。安装驱动、下载模型与实机验证步骤见 [Intel NPU 使用手册](https://hoshi.iamcheyan.com/docs.html#npu)。

### 回答风格（`/style`）

`/style` 支持 `brief`、`normal`、`detailed` 和 `chat-only`，默认 `normal` 不注入任何额外风格词。选择会立即保存：

- `brief`：短英文指令要求先给结论、只保留必要细节、答完即止，禁止开场白、重复和结束语。对 4B 小模型比“请回答简单一点”这类抽象措辞更有效。
- `detailed`：要求展开推理、关键细节、边界条件和具体示例；涉及代码时给出准确的文件与行号。
- `chat-only`：纯聊天。明确要求模型直接回答问题，并暂停文件工具、语义检索和联网搜索。切回其他风格后按原工具设置运行。
- 回复语言始终跟随用户提问，不会因为指令是英文而改成英文回答。

推理过程已由 `/think` 单独控制。

### XERJ 项目搜索

先运行 `hoshi plugins install xerj`，再用 `hoshi plugins enable xerj` 显式启用对应平台的可执行插件。在设置中打开 **XERJ**，也可以输入 /xerj。插件包含固定 `1.0.0-rc.105` 版程序，安装后不会自动下载额外的 XERJ runtime。

- **打开**：直接问「这个项目在哪里实现 Vim 会话浏览？」。首次项目检索自动建立索引，以后只重新索引变动文件。本机检索使用已安装且启用的 XERJ 插件程序；下载和校验发生在显式安装插件时。配置了自定义向量服务时，项目检索沿用该服务。
- **首次建索引**：对话里会显示索引进度（已处理片段 / 总数 / 用时）。中途按 Ctrl+C 不会丢掉工作——索引会留在后台继续建立，状态栏和完成提示会告诉你进度，建好后同一段对话里提问即可直接检索。
- **关闭**：关闭项目搜索但保留插件和索引数据，之后可以重新开启。
- **关闭并清除**：确认后清除项目搜索缓存和索引数据。原始文件和聊天历史会保留；插件本身通过 `hoshi plugins remove xerj` 单独卸载。

使用项目检索时需启用聊天工具。输入 `/index status` 查看索引状态，或用 `/index build` 手动建索引。

### 联网搜索（可选）

配置搜索供应商后即可使用 `web_search`。`/style chat-only` 暂停模型调用该工具。

支持三种供应商：

| 供应商 | 免费额度/条件 | 说明 |
|---|---|---|
| [Tavily](https://www.tavily.com/pricing) | 每月 1000 credits，无需信用卡 | AI 优化搜索，返回标题、URL 和内容片段；设置 `TAVILY_API_KEY` 后自动启用 |
| [Brave Search](https://brave.com/search/api/) | 每月 $5 免费额度，约 1000 次请求 | 自有索引，响应快；设置 `BRAVE_API_KEY` 后自动启用 |
| [SearXNG](https://docs.searxng.org/dev/search_api.html) | 自建免费 | 需要自己的实例并开启 `format=json`；公共实例通常关闭 JSON，不建议依赖 |

[Google Custom Search JSON API](https://developers.google.com/custom-search/v1/overview) 已对新增用户关闭，并将在 2027-01-01 停止服务；DuckDuckGo HTML 没有正式 API，实测会触发反爬验证，因此没有作为默认方案。

```toml
[search]
provider = "tavily"       # brave / tavily / searxng
endpoint = "https://api.tavily.com/search"
api_key_env = "TAVILY_API_KEY"
max_results = 5
timeout = "20s"           # 5s–2m
# enabled = false         # 可选；显式关闭
```

也可以完全不写 `[search]`：检测到 `TAVILY_API_KEY` 或 `BRAVE_API_KEY` 时会自动使用对应供应商。自建 SearXNG 必须显式填写 `provider = "searxng"` 和 `endpoint`。

`web_search` 只返回标题、URL 和短片段，不自动抓取网页正文；模型可以据 URL 继续向你确认或再结合本地文件。查询会发送到所选供应商，注意隐私和额度。当前 Pi 的 coding-agent 没有内置的通用客户端搜索工具，它主要映射 Claude Code 的 `WebSearch` / `WebFetch` 工具名，或通过 MCP/扩展接入；这里的实现是 hoshi 自己的纯 Go 适配层。

### 模型按需只读本地文件（Pi 同款精简工具集）

OpenAI 兼容、Anthropic 与 AWS Bedrock 后端默认可在需要代码或文档上下文时按需调用四个纯 Go 只读工具：

- `ls`：按字母顺序列出目录项（目录带 `/` 后缀），默认最多 150 项。
- `find`：按 glob 模式查找文件（尊重 `.gitignore`），默认最多 100 项。
- `grep`：按正则或字面量搜索 UTF-8 文本文件（尊重 `.gitignore`、单行截断 240 字符），默认最多 50 条匹配。
- `read`：按 1-based `offset` 与 `limit` 流式读取 UTF-8 文本片段，默认最多 200 行 / 12 KiB。若模型把目录传给 `read`，会返回该目录的受限列表并提示优先使用 `ls`，不再直接报错。

所有工具只读，默认允许用绝对路径或 `~/` 访问其他本地目录，方便跨仓库查资料；相对路径仍以当前工作目录为基准。仍会屏蔽 `.git`、`.ssh`、`.aws`、`.gnupg`、`.kube`、`secrets`、`.env`（`.env.example` 除外）及密钥/证书文件，拒绝 `/proc`、`/sys`、`/dev`，并拒绝工作区内相对路径通过符号链接逃逸。用 `[chat] read_outside = false` 或 `--no-read-outside` 可恢复为仅限当前工作区。不会执行命令或修改任何文件。工具可连续调用，结果过长时按工具提示缩小查询或分页读取。纯聊天时可用 `/style chat-only` 或 `--no-tools` 关闭工具以获得零工具开销。`@` 仍可用于手动附加文件。

### 用 @ 附上本地文件

在交互输入框开头、空白或附件后输入 `@`，从当前目录选择文件。输入部分文件名过滤，↑↓ 移动，Enter 或 Tab 进入目录或选中文件。也可以输入相对路径或绝对路径。以点开头可查找隐藏文件。Esc 保留已输入的 `@文字`，邮箱地址和粘贴的代码按原文处理。

选中文件后会回到草稿，可以继续写问题、再选文件，或用 Backspace 删除光标前的附件。最后按 Enter 才发送。UTF-8 文本文件在选中时读取，发送时附上路径和完整正文，单文件上限 16 MiB，整个请求受模型服务的上下文容量约束。PNG 和 JPEG 走图片附件流程，需要支持图片的模型。

### 多行文本与代码粘贴

从网页、编辑器或日志窗口复制内容后，用终端普通粘贴（Windows Terminal 通常为 Ctrl+Shift+V）。在支持 bracketed paste 的终端/tmux 中，最多 10 行且不超过 1000 字符的文本直接显示在输入框里，方便检查和改动短代码片段。超过 10 行或 1000 字符时显示为 `[粘贴 #1 · +12 行]` 或 `[粘贴 #2 · 1200 字符]` 这样的单个占位符，避免长代码刷满输入框。可混合输入文字、图片和多个文本块，粘贴不会自动发送，也不会触发图片剪贴板读取。单次文本粘贴上限为 16 MiB。

用方向键跨过整个块；Backspace 或 Delete 删除该块，Ctrl+X 再 Ctrl+E 展开光标旁的文本块，之后像普通文字一样编辑。按 Enter 发送后，终端会在原位置显示展开的文本。发送给模型及保存到历史的内容也会保留换行、空白、代码缩进和 Markdown。折叠只整理界面，不减少这些文本的 Token，仍计入模型服务的上下文容量。

终端接收的是剪贴板中的纯文本，不保留网页字体、颜色或 HTML/RTF 排版，也不自动上传文件。超过 16 MiB 的文本会提示且不插入。输入历史恢复的是展开后的文字，图片不会自动重发。

实现方式参考 [Codex 的大段粘贴占位符](https://github.com/openai/codex/blob/afe555b9d3e95b4f58b247212565070f1555bc5d/codex-rs/tui/src/bottom_pane/chat_composer.rs)和 [OpenCode 的粘贴文本块](https://github.com/anomalyco/opencode/blob/08cc1967e2bbf97e12381d25f9ae58cb5c74a51b/packages/tui/src/component/prompt/index.tsx#L1444-L1516)，没有引入 Agent 框架。

### 本地视觉模型响应超时

Qwen3-VL 等本地模型可能需要较长时间加载权重或编码图片。兼容后端默认允许等待 **5 分钟**而不是旧版的 60 秒；这是等待响应数据的空闲上限，每收到一批数据会重新计时，不是总运行时限。连接超时仍为 5 秒，Bedrock 的等待设置不变。可用 `Ctrl+C` 随时取消，连接超时、读取超时和已开始的回复都不会自动重试。

例如，在 Ollama 已运行并下载模型后：

```bash
hoshi --provider openai --model qwen3-vl:4b --response-timeout 10m
```

也可在配置文件 `[openai]` 下设置 `response_timeout = "10m"`（支持 1 秒至 1 小时）；`/config` 会显示有效值。命令行参数优先。若仍超时，检查 Ollama 服务是否仍在加载或推理，以及内存、显存是否足够；先试一张较小的图片，或在服务支持时用 `/think off` 降低推理耗时。当前开发环境没有运行真实 Qwen3-VL，慢响应路径使用本地 HTTP 模拟服务验证。

### 模型推理开关

`/think on` 请求开启扩展推理，`/think off` 请求关闭，`/think auto` 恢复模型默认行为。默认值现在是 **off**，首次启动和没有 `[chat] thinking` 配置时不会主动请求思考。切换立即影响后续请求并保存到本地偏好，重启后继续使用；不改写 TOML 配置文件。`/think` 或 `/config` 可查看当前模式。启动时用 `hoshi --thinking off`，或在配置的 `[chat]` 中设置 `thinking = "off"` 来固定启动模式；命令行参数优先。

- **AWS Bedrock**：支持识别出的 Claude 推理模型，包括 `jp.anthropic.claude-haiku-5-5`。旧版手动推理模型使用 1024 Token 的思考预算，服务的输出容量需高于思考预算。不能关闭推理的模型或未识别的模型 ID 会报提示，可用 `auto` 恢复兼容模式。
- **Ollama / OpenAI 兼容端点**：分别发送 `reasoning_effort: "low"` 或 `"none"`。端点和模型必须支持相应值；例如 Ollama 的 GPT-OSS 会把 `none` 当作低推理而不是完全关闭。若服务以结构化错误明确拒绝关闭推理参数，Hoshi 会省略该参数重试一次，并继续过滤推理标记。若服务明确拒绝流式用量参数，Hoshi 可省略该参数重试一次，继续流式输出。开启推理被拒绝时，可用 `auto`。

单独返回的推理字段不会显示、保存或加入下一轮。启用推理可能增加耗时和输出 Token。参考 [AWS Bedrock 自适应推理](https://docs.aws.amazon.com/bedrock/latest/userguide/claude-messages-adaptive-thinking.html)和 [Ollama 兼容接口](https://docs.ollama.com/api/openai-compatibility)。

### 下载 Ollama Qwen3 4B 并关闭思考

Ollama 的 `qwen3:4b` 当前指向 Qwen3 2507 Thinking 版。它会生成推理内容，即使请求传入 `think: false`。需要直接回答时使用同系列的 `qwen3:4b-instruct`。Instruct 默认量化版约 2.5 GB。参见 [Ollama 模型标签](https://ollama.com/library/qwen3/tags)和 [Qwen 官方说明](https://qwen.readthedocs.io/en/latest/getting_started/quickstart.html)。

在运行 Ollama 的机器上执行以下命令。如果服务尚未启动，在另一个终端运行 `ollama serve`。

```bash
# 下载关闭思考时使用的模型
ollama pull qwen3:4b-instruct

# 可选：同时保留推理模式，已安装可跳过
ollama pull qwen3:4b

# 确认下载完成
ollama list
```

只想在 Ollama 中试用，可以直接运行 `ollama run qwen3:4b-instruct`。在包含此修复的 hoshi（hx90 上为 `v0.0.15-dev`）中，从本机默认 Ollama 端点启动：

```bash
hoshi --provider openai --model qwen3:4b --thinking off
```

- `/think off` 将 `qwen3:4b`、`qwen3:4b-thinking` 和 `qwen3:4b-thinking-2507-q4_K_M` 的后续请求发给 `qwen3:4b-instruct`，正文随生成流式显示。缺少 Instruct 权重时会提示下载。
- `/think on` 或 `/think auto` 恢复使用原选模型。`/config` 和 `hoshi --current-model` 可查看实际请求使用的模型。
- 只下载了 Instruct，或仍使用 GitHub Release `v0.0.14` 时，可直接运行 `hoshi --provider openai --model qwen3:4b-instruct --thinking auto`。旧版没有自动切换能力。

hx90 实测提问「你是谁？只用一句话回答」，模型已加载时约 **0.13 秒显示首字、1.91 秒答完**。首次加载模型会增加等待时间。

## 发布

推送 `main` 会运行 Go 测试、构建 Linux、Windows、macOS 的 `amd64` / `arm64`，并自动创建一个新的稳定 patch 版本。这样安装的二进制可以直接运行 `hoshi update` 获取。需要提高版本号的 minor 或 major 时，在 GitHub Actions 手动运行 **Go build and release**，选择 `main` 和对应的 bump 类型，或用：

```bash
gh workflow run go-release.yml --ref main -f bump=patch
```

工作流自动分配下一个 `vX.Y.Z`，把版本写入二进制并发布六个平台架构组合，同时附带 `hoshi-plugin-vim-browser.zip` 和六个平台的 `hoshi-plugin-xerj-{os}-{arch}.zip`。`SHA256SUMS` 覆盖全部主程序和插件 ZIP。普通分支推送不会自动成为正式 Release。

Web/Vim 插件只拆出页面资源和浏览行为配置，HTTP 服务、模型调用、终端输入与渲染基础机制仍在 Hoshi 核心。插件安装后默认关闭，需显式启用；管理命令、清单格式、许可证及本地打包方法见 [插件文档](docs/plugins.md)。

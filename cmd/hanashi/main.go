package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/images"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
	"github.com/iamcheyan/hoshi/internal/update"
	"golang.org/x/term"
)

var version = "dev"

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, in *os.File, out, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "update" {
		if len(args) != 1 {
			fmt.Fprintln(stderr, "Usage: hanashi update")
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := update.Run(ctx, version, out); err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		return 0
	}
	manageModels := len(args) > 0 && args[0] == "model"
	if manageModels {
		args = args[1:]
	}
	var opt store.Options
	var showVersion, clipboard, current bool
	var saveImages, stream bool
	var prompt, stdinFlag string
	flags := flag.NewFlagSet("hanashi", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opt.ConfigPath, "config", "", "TOML config file")
	flags.StringVar(&opt.Provider, "provider", "", "bedrock or openai")
	flags.StringVar(&opt.Endpoint, "endpoint", "", "full Chat Completions URL")
	flags.StringVar(&opt.Region, "region", "", "AWS Region")
	flags.StringVar(&opt.Profile, "profile", "", "AWS Profile")
	flags.StringVar(&opt.Model, "model", "", "model ID or alias")
	flags.StringVar(&opt.Thinking, "thinking", "", "model thinking: auto, on, or off")
	flags.StringVar(&opt.ResponseTimeout, "response-timeout", "", "OpenAI-compatible response idle timeout, e.g. 5m or 10m")
	flags.StringVar(&opt.Language, "lang", "", "zh, en or ja")
	flags.StringVar(&prompt, "prompt", "", "send one message and exit")
	flags.StringVar(&prompt, "p", "", "send one message and exit (shorthand)")
	flags.StringVar(&stdinFlag, "stdin", "", "read message text from stdin (use --stdin -)")
	flags.IntVar(&opt.MaxInput, "max-input-tokens", 0, "estimated input token budget")
	flags.IntVar(&opt.MaxOutput, "max-output-tokens", 0, "maximum output tokens")
	flags.BoolVar(&opt.NoHistory, "no-history", false, "do not read or save chat history or preferences")
	flags.BoolVar(&opt.NoSaveImages, "no-save-images", false, "remember not to save new image bytes")
	flags.BoolVar(&saveImages, "save-images", false, "save new image bytes; use --save-images=false to disable")
	flags.BoolVar(&stream, "stream", true, "OpenAI-compatible streaming; use --stream=false for JSON")
	flags.BoolVar(&clipboard, "check-clipboard", false, "read Windows clipboard image locally and report its size")
	flags.BoolVar(&current, "current-model", false, "print the effective model and exit")
	flags.BoolVar(&showVersion, "version", false, "print version and exit")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: hanashi [options] [--prompt TEXT] [--stdin -] | hanashi model [options] | hanashi update")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "save-images":
			opt.SaveImages = &saveImages
		case "stream":
			opt.Stream = &stream
		}
	})
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if showVersion {
		fmt.Fprintln(out, "hanashi", version)
		return 0
	}
	cfg, err := store.Load(opt)
	if err != nil {
		fmt.Fprintln(stderr, clean(err.Error()))
		return 1
	}
	if clipboard {
		img, e := images.Paste(context.Background(), cfg.MaxEdge, cfg.MaxBytes)
		if e != nil {
			fmt.Fprintln(stderr, clean(e.Error()))
			return 1
		}
		fmt.Fprintf(out, "%d×%d · %.1f KiB · %s\n", img.Width, img.Height, float64(len(img.Data))/1024, img.Format)
		return 0
	}
	h := store.Store{Root: cfg.ConversationDir, Enabled: cfg.History, SaveImages: cfg.SaveImages}
	p := store.Store{Root: cfg.StateDir, Enabled: cfg.History}
	lang := cfg.Language
	if opt.Language == "" {
		if saved := p.Language(); saved != "" {
			lang = saved
		}
	}
	model := cfg.Model
	if opt.Model == "" {
		if last := h.LastModel(); last != "" {
			model = last
		}
	}
	interactive := in != nil && term.IsTerminal(int(in.Fd())) && prompt == "" && stdinFlag == ""
	if !current && !interactive && stdinFlag == "" && in != nil && !term.IsTerminal(int(in.Fd())) {
		// A pipe is a convenient one-shot input source.
		stdinFlag = "-"
	}
	if !current && !interactive && prompt == "" && stdinFlag == "" {
		fmt.Fprintln(stderr, "hanashi requires an interactive terminal or --prompt/--stdin")
		return 1
	}
	editor := terminal.New(in, out)
	firstSetup := !current && model == "" && !cfg.ProviderConfigured &&
		cfg.Region == "" && cfg.Profile == "" && len(cfg.Models) == 0
	if firstSetup && interactive {
		ui := app{lang: lang}
		services := []string{
			ui.tr("本机 Ollama · 选择或下载模型", "Local Ollama · Select or download a model", "ローカル Ollama · モデル選択・ダウンロード"),
			ui.tr("AWS Bedrock · 使用已有配置", "AWS Bedrock · Use existing configuration", "AWS Bedrock · 既存の設定を使用"),
		}
		detected := chat.AvailableProviders()
		for _, provider := range detected {
			services = append(services, provider.Name)
		}
		idx, err := editor.Select(ui.tr("首次使用 · 选择模型服务", "First use · Choose a model service", "初回設定 · モデルサービスを選択"), services)

		if err != nil || idx < 0 {
			return 0
		}
		if idx == 0 || idx >= 2 {
			opt.Provider = "openai"
			opt.Endpoint = "http://localhost:11434/v1/chat/completions"
			if idx >= 2 {
				opt.Endpoint = detected[idx-2].Endpoint
			}
			cfg, err = store.Load(opt)
			if err != nil {
				fmt.Fprintln(stderr, clean(err.Error()))
				return 1
			}
			h = store.Store{Root: cfg.ConversationDir, Enabled: cfg.History, SaveImages: cfg.SaveImages}
			model = cfg.Model
			if last := h.LastModel(); last != "" {
				model = last
			}
		}
	}
	var backend chat.Backend
	if cfg.Provider == "openai" {
		backend = chat.NewOpenAIWithReadTimeout(cfg.Endpoint, cfg.Stream, cfg.ResponseTimeout)
	} else {
		backend = chat.NewBedrock(cfg.Region, cfg.Profile)
	}
	if current {
		if openai, ok := backend.(*chat.OpenAI); ok {
			model = openai.EffectiveModel(model, cfg.Thinking)
		}
		if model != "" {
			fmt.Fprintln(out, clean(model))
		}
		return 0
	}
	a := &app{cfg: cfg, history: h, prefs: p, lang: lang, backend: backend, out: out, editor: editor}
	a.session = h.New(a.tr("未命名", "Untitled", "無題"), model)
	if !interactive && !current && model == "" {
		fmt.Fprintln(stderr, "select a model with --model or configure one before using --prompt/--stdin")
		return 1
	}
	if interactive && (manageModels || model == "" || firstSetup && cfg.Provider == "openai") {
		selected, ok := a.chooseModel()
		if ok {
			if err := a.history.SaveModel(selected); err != nil {
				fmt.Fprintln(stderr, clean(err.Error()))
				return 1
			}
			// The menu choice takes priority over the model used to open it.
			opt.Model = ""
			a.session.Model = selected
		} else if manageModels || firstSetup && cfg.Provider == "openai" {
			return 0
		}
	}
	a.rememberStartup(opt)
	if manageModels {
		a.showModel()
		return 0
	}
	if f, ok := out.(*os.File); ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
		a.color = os.Getenv("NO_COLOR") == ""
		a.replySize = func() (int, int) {
			width, height, _ := term.GetSize(int(f.Fd()))
			if width <= 0 || height <= 0 {
				return 80, 24
			}
			return width, height
		}
		width, _ := a.replySize()
		a.markdown, _ = newReplyRenderer(width)
	}
	a.editor.ReadFile = a.readFile
	a.editor.ImageLabel = func(img chat.Image) string {
		name := img.Name
		if name == "" {
			name = a.tr("图片", "image", "画像")
		}
		if utf8.RuneCountInString(name) > 24 {
			name = string([]rune(name)[:21]) + "…"
		}
		return fmt.Sprintf("[%s · %d×%d · %.1f KiB]", name, img.Width, img.Height, float64(len(img.Data))/1024)
	}
	a.editor.PasteLabel = func(number, lines, chars int) string {
		if lines > 1 {
			return fmt.Sprintf(a.tr("[粘贴 #%d · +%d 行]", "[Pasted #%d · +%d lines]", "[貼り付け #%d · +%d 行]"), number, lines-1)
		}
		return fmt.Sprintf(a.tr("[粘贴 #%d · %d 字符]", "[Pasted #%d · %d chars]", "[貼り付け #%d · %d 文字]"), number, chars)
	}
	if !interactive {
		message, readErr := readOneShot(in, prompt, stdinFlag)
		if readErr != nil {
			fmt.Fprintln(stderr, clean(readErr.Error()))
			return 2
		}
		if strings.TrimSpace(message) == "" {
			fmt.Fprintln(stderr, "empty message")
			return 2
		}
		a.literalInput = true
		a.dispatch([]terminal.Part{{Text: message}})
		if a.requestFailed {
			return 1
		}
		return 0
	}
	if a.replySize != nil {
		base := a.replySize
		a.replySize = func() (int, int) {
			width, height := base()
			if height > 4 {
				height -= 2
			}
			return width, height
		}
		a.editor.SetBottom(a.footerLines)
		defer a.editor.ReleaseBottom()
		a.editor.PaintBottom()
	}
	a.welcome()
	for {
		parts, e := a.editor.Read(a.draft, a.paste, func(e error) { a.problem(e) })
		if errors.Is(e, io.EOF) {
			return 0
		}
		if errors.Is(e, terminal.ErrInterrupted) {
			a.draft = nil
			continue
		}
		if e != nil {
			fmt.Fprintln(stderr, clean(e.Error()))
			return 1
		}
		if !a.dispatch(parts) {
			return 0
		}
		a.editor.PaintBottom()
	}
}

type app struct {
	cfg            store.Settings
	history, prefs store.Store
	session        store.Session
	lang           string
	backend        chat.Backend
	out            io.Writer
	editor         *terminal.Editor
	draft          []terminal.Part
	markdown       *glamour.TermRenderer
	replySize      func() (int, int)
	color          bool
	requestFailed  bool
	literalInput   bool
	branch         string
	branchAt       time.Time
}

func readOneShot(in *os.File, prompt, stdinFlag string) (string, error) {
	var input string
	if stdinFlag != "" {
		if stdinFlag != "-" {
			return "", errors.New("--stdin only accepts '-'")
		}
		if in == nil {
			return "", errors.New("stdin is unavailable")
		}
		const maxInputBytes = 16 << 20
		data, err := io.ReadAll(io.LimitReader(in, maxInputBytes+1))
		if err != nil {
			return "", err
		}
		if len(data) > maxInputBytes {
			return "", errors.New("stdin input exceeds 16 MiB")
		}
		input = string(data)
	}
	if prompt != "" && input != "" {
		input = prompt + "\n" + input
	} else if prompt != "" {
		input = prompt
	}
	if len(input) > 16<<20 {
		return "", errors.New("message exceeds 16 MiB")
	}
	return input, nil
}

func (a *app) tr(zh, en, ja string) string {
	switch a.lang {
	case "en":
		return en
	case "ja":
		return ja
	}
	return zh
}

func isDefaultSessionName(name string) bool {
	return name == "未命名" || name == "Untitled" || name == "無題"
}

func sessionTitle(message string) string {
	line := strings.TrimSpace(strings.SplitN(message, "\n", 2)[0])
	line = strings.Join(strings.Fields(line), " ")
	runes := []rune(line)
	if len(runes) > 48 {
		line = string(runes[:47]) + "…"
	}
	return line
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 32 && r != '\n' && r != '\t') || (r >= 127 && r <= 159) {
			return -1
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// line prints application text, not the user's message or the model's reply.
func (a *app) line(s string) {
	s = clean(s)
	if a.color {
		fmt.Fprintf(a.out, "\x1b[90m%s\x1b[39m\n", s)
		return
	}
	fmt.Fprintln(a.out, s)
}
func (a *app) accent(text string) {
	if a.color {
		fmt.Fprintf(a.out, "\x1b[1;35m%s\x1b[0m\n", text)
	} else {
		fmt.Fprintln(a.out, text)
	}
}

func (a *app) welcome() {
	if a.replySize == nil {
		a.line("✦ hoshi · /help · /model")
		a.showModel()
		return
	}
	width, _ := a.replySize()
	art := []string{"       ✦", "    ╱  │  ╲", "✦ ── ✦ ── ✦", "    ╲  │  ╱", "       ✦"}
	model := a.effectiveModel()
	right := []string{
		a.tr("欢迎使用 hoshi", "Welcome to hoshi", "hoshi へようこそ"),
		a.tr("轻量终端 harness · 选好上下文，直接问模型。", "A light terminal harness · choose context, ask directly.", "軽量ターミナル harness · 文脈を選んで、モデルに直接聞く。"),
		"https://hoshi.iamcheyan.com",
		fmt.Sprintf(a.tr("版本 %s · 模型：%s", "Version %s · Model: %s", "バージョン %s · モデル：%s"), version, model),
		a.tr("/help 命令 · /session 会话", "/help commands · /session conversations", "/help コマンド · /session 会話"),
	}
	fmt.Fprintln(a.out)
	leftWidth := 17
	if width < 68 {
		for _, line := range art {
			if a.color {
				fmt.Fprintf(a.out, "\x1b[1;35m%s\x1b[0m\n", line)
			} else {
				fmt.Fprintln(a.out, line)
			}
		}
		for _, line := range right {
			a.line(ansi.Truncate(line, width-2, "…"))
		}
	} else {
		for i, line := range right {
			line = ansi.Truncate(line, width-leftWidth-2, "…")
			padding := max(1, leftWidth-ansi.StringWidth(art[i])+2)
			if a.color {
				fmt.Fprintf(a.out, "\x1b[1;35m%s\x1b[0m%s%s\n", art[i], strings.Repeat(" ", padding), line)
			} else {
				fmt.Fprintf(a.out, "%s%s%s\n", art[i], strings.Repeat(" ", padding), line)
			}
		}
	}
	a.accent(strings.Repeat("─", min(width, 54)))
	fmt.Fprintln(a.out)
}

func (a *app) problem(e error) {
	if e != nil {
		a.line(a.tr("错误：", "Error: ", "エラー：") + e.Error())
	}
}
func (a *app) effectiveModel() string {
	if backend, ok := a.backend.(*chat.OpenAI); ok {
		return backend.EffectiveModel(a.session.Model, a.cfg.Thinking)
	}
	return a.session.Model
}

func (a *app) showModel() {
	model := a.effectiveModel()
	if model != a.session.Model {
		model += " (" + a.session.Model + " · /think off)"
	}
	if model == "" {
		model = a.tr("未设置", "not set", "未設定")
	}
	a.line(a.tr("当前模型：", "Current model: ", "現在のモデル：") + model + " · " + a.cfg.Provider)
}
func (a *app) showThinking() {
	mode := a.cfg.Thinking
	if mode == "" {
		mode = chat.ThinkingAuto
	}
	a.line(a.tr("推理模式：", "Thinking mode: ", "推論モード：") + string(mode))
}

func (a *app) formatReply(s string) string {
	s = clean(s)
	if a.markdown != nil {
		if rendered, err := a.markdown.Render(s); err == nil {
			rendered = safeMarkdownOutput(rendered)
			if !a.color {
				rendered = sgr.ReplaceAllString(rendered, "")
			}
			return rendered
		}
	}
	return s + "\n"
}

func (a *app) renderReply(s string) { fmt.Fprint(a.out, a.formatReply(s)) }
func (a *app) textOnly() bool       { v := a.cfg.ModelInfo(a.session.Model).Vision; return v != nil && !*v }
func (a *app) imageBlocked() error {
	return errors.New(a.tr("当前模型不支持图片。", "The current model does not support images.", "現在のモデルは画像に対応していません。"))
}
func (a *app) paste() (chat.Image, error) {
	if a.textOnly() {
		return chat.Image{}, a.imageBlocked()
	}
	return images.Paste(context.Background(), a.cfg.MaxEdge, a.cfg.MaxBytes)
}

func (a *app) dispatch(parts []terminal.Part) bool {
	a.requestFailed = false
	var text strings.Builder
	var imgs []chat.Image
	var pending []terminal.Part
	hasPaste := false
	for _, p := range parts {
		if p.Image != nil {
			imgs = append(imgs, *p.Image)
			pending = append(pending, p)
		} else if p.Paste != nil {
			hasPaste = true
			text.WriteString(*p.Paste)
		} else if p.File != nil {
			hasPaste = true
			fmt.Fprintf(&text, "\n<file path=%q>\n%s\n</file>\n", p.File.Name, p.File.Text)
		} else {
			text.WriteString(p.Text)
		}
	}
	msg := text.String()
	if !a.literalInput && !hasPaste && strings.HasPrefix(msg, "/") && !strings.HasPrefix(msg, "//") && !strings.Contains(msg, "\n") {
		a.draft = pending
		if a.editor != nil {
			a.editor.Remember(msg)
		}
		return a.command(msg)
	}
	if strings.TrimSpace(msg) == "" && len(imgs) == 0 {
		a.draft = nil
		return true
	}
	a.draft = parts
	if !a.literalInput && !hasPaste && strings.HasPrefix(msg, "//") {
		msg = msg[1:]
	}
	if a.session.Model == "" {
		a.problem(errors.New(a.tr("请先用 /model <ID> 设置模型。", "Choose a model with /model <ID>.", "/model <ID> でモデルを選んでください。")))
		a.requestFailed = true
		return true
	}
	if len(imgs) > 0 && a.textOnly() {
		a.problem(a.imageBlocked())
		a.requestFailed = true
		return true
	}
	total := 0
	for _, i := range imgs {
		total += len(i.Data)
	}
	if len(imgs) > 20 || total > 15_000_000 {
		a.problem(errors.New(a.tr("最多 20 张图片，合计不超过 15 MB。", "Attach at most 20 images and 15 MB total.", "画像は最大 20 枚、合計 15 MB までです。")))
		a.requestFailed = true
		return true
	}
	var history []chat.Pair
	for _, t := range a.session.Turns[min(max(a.session.ContextStart, 0), len(a.session.Turns)):] {
		if t.Status == "complete" && strings.TrimSpace(t.User) != "" && strings.TrimSpace(t.Assistant) != "" {
			history = append(history, chat.Pair{User: t.User, Assistant: t.Assistant})
		}
	}
	requestSystem := a.cfg.System
	var toolDefinitions []chat.ToolDefinition
	if backend, ok := a.backend.(*chat.OpenAI); ok && backend.SupportsTools() && a.cfg.MaxInput > toolInputReserve+toolSchemaBudget {
		requestSystem = strings.TrimSpace(requestSystem + "\n\nWhen the user asks to read, inspect, quote, summarize, or answer from a workspace file, you MUST call read_file before answering. Never claim that file access is unavailable when read_file is available. For other requests, use read_file only when workspace context is needed.")
		toolDefinitions = []chat.ToolDefinition{readFileTool}
	}
	inputBudget := a.cfg.MaxInput
	if len(toolDefinitions) > 0 {
		inputBudget -= toolInputReserve + toolSchemaBudget
	}
	req, estimated, dropped, err := chat.Trim(chat.Request{Model: a.session.Model, Text: msg, System: requestSystem, History: history, Images: imgs, Tools: toolDefinitions, MaxOutput: a.cfg.MaxOutput, Thinking: a.cfg.Thinking}, inputBudget)
	if err == nil && len(toolDefinitions) > 0 {
		estimated += toolSchemaBudget
		req.ToolHandler = workspaceFileTool
		if requiresReadFile(msg) {
			req.ToolChoice = "required"
		}
	}
	if err != nil {
		a.problem(err)
		a.requestFailed = true
		return true
	}
	if a.editor != nil && msg != "" {
		a.editor.Remember(msg)
	}
	if a.replySize != nil {
		fmt.Fprintln(a.out)
		a.accent("✦ hoshi")
		a.line(fmt.Sprintf(a.tr("预计输入约 %d Token", "Estimated input: about %d tokens", "入力推定：約 %d トークン"), estimated))
		if dropped > 0 {
			a.line(fmt.Sprintf(a.tr("上下文已略去 %d 轮", "%d earlier turns omitted", "以前の %d ターンを省略"), dropped))
		}
	} else {
		a.line(fmt.Sprintf(a.tr("预计输入 %d Token · 略去 %d 轮 · Ctrl+C 中断", "Estimated input: %d tokens · %d turns omitted · Ctrl+C to cancel", "入力推定 %d トークン · %d ターン省略 · Ctrl+C で中断"), estimated, dropped))
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	var streamed bool
	started := time.Now()
	preview := replyPreview{out: a.out, size: a.replySize, render: a.formatReply, color: a.color}
	stopSpinner := func() {}
	if a.markdown != nil {
		stopSpinner = preview.showSpinner(a.tr("正在生成回答…", "Generating response…", "回答を生成中…"))
	}
	if len(toolDefinitions) > 0 {
		req.OnToolCall = func(chat.ToolCall) {
			stopSpinner()
			a.line(a.tr("读取工作区文件…", "Reading a workspace file…", "ワークスペースのファイルを読み込み中…"))
			streamed = false
			if a.markdown != nil {
				stopSpinner = preview.showSpinner(a.tr("读取文件后继续生成…", "Reading file, then continuing…", "ファイルを読み、回答を続けます…"))
			}
		}
	}
	result := a.backend.Send(ctx, req, func(s string) {
		if a.markdown != nil {
			if !streamed {
				if strings.TrimSpace(s) == "" {
					preview.text.WriteString(s)
					return
				}
				stopSpinner()
				streamed = true
			}
			preview.feed(s)
		} else {
			streamed = true
			fmt.Fprint(a.out, clean(s))
		}
	})
	stopSpinner()
	canceled := ctx.Err() != nil
	cancel()
	preview.clear()
	if a.markdown != nil && result.Text != "" {
		a.renderReply(result.Text)
	} else if streamed {
		fmt.Fprintln(a.out)
	} else if result.Text != "" {
		a.renderReply(result.Text)
	}
	status := "complete"
	if canceled || result.StopReason == "interrupted" {
		status = "interrupted"
	} else if result.Err != nil {
		status = "error"
	}
	if status != "complete" {
		a.requestFailed = true
	}
	a.problem(result.Err)
	if result.Err == nil && result.StopReason == "max_tokens" {
		a.line(a.tr("已达到输出上限。", "Output token limit reached.", "出力トークン上限に達しました。"))
	}
	t := store.Turn{Model: a.effectiveModel(), User: msg, Assistant: result.Text, Usage: result.Usage, Status: status, Timestamp: time.Now().UTC().Format(time.RFC3339Nano)}
	if price, ok := a.modelPrice(t.Model); ok {
		if cost, ok := chat.EstimateCost(price, t.Usage); ok {
			t.EstimatedCost, t.CostSource = &cost, price.Source
		}
	}
	for _, img := range imgs {
		t.Attachments = append(t.Attachments, store.Attachment{Name: img.Name, Format: img.Format, Width: img.Width, Height: img.Height, Size: len(img.Data)})
	}
	before := len(a.session.Turns)
	if status == "complete" && isDefaultSessionName(a.session.Name) {
		if title := sessionTitle(msg); title != "" {
			a.session.Name = title
			if e := a.history.State(&a.session); e != nil {
				a.problem(e)
			}
		}
	}
	if e := a.history.SaveTurn(&a.session, t, imgs); e != nil {
		a.problem(e)
		if len(a.session.Turns) == before {
			a.session.Turns = append(a.session.Turns, t)
		}
	}
	if status == "complete" {
		a.draft = nil
		a.problem(a.history.SaveModel(a.session.Model))
	} else {
		a.draft = parts
	}
	elapsed := time.Since(started)
	if a.replySize == nil {
		a.tokens(t.Usage, t.Model, elapsed)
	} else {
		summary := fmt.Sprintf("%.1fs", elapsed.Seconds())
		if u := t.Usage; u != nil {
			summary += fmt.Sprintf("  ·  ↑ %d  ↓ %d tok  ·  %.1f tok/s", u.InputTokens, u.OutputTokens, float64(u.OutputTokens)/elapsed.Seconds())
			if t.EstimatedCost != nil {
				summary += fmt.Sprintf("  ·  ≈$%.6f", *t.EstimatedCost)
			} else {
				summary += "  ·  $?"
			}
		}
		a.line(summary)
		fmt.Fprintln(a.out)
	}
	return true
}

func (a *app) tokens(usage *chat.Usage, model string, elapsed time.Duration) {
	if model != "" {
		if usage == nil {
			a.line(a.tr("本次 Token：未知", "Request tokens: unknown", "今回のトークン：不明"))
		} else {
			a.line(fmt.Sprintf(a.tr("本次 Token：输入 %d / 输出 %d / 总计 %d", "Request tokens: input %d / output %d / total %d", "今回のトークン：入力 %d / 出力 %d / 合計 %d"), usage.InputTokens, usage.OutputTokens, usage.TotalTokens))
			if elapsed > 0 {
				rate := float64(usage.OutputTokens) / elapsed.Seconds()
				a.line(fmt.Sprintf(a.tr("输出速度：%.2f Token/秒", "Output speed: %.2f tokens/s", "出力速度：%.2f Token/秒"), rate))
			}
			if v, ok := a.cost(model, usage); ok {
				a.line(fmt.Sprintf(a.tr("预估 US$%.8f", "Estimated US$%.8f", "推定 US$%.8f"), v))
			}
		}
	}
	tally, total, unknown, unpriced := a.sessionUsage()
	a.line(fmt.Sprintf(a.tr("会话累计：输入 %d / 输出 %d / 总计 %d（未知 %d 次）", "Session tokens: input %d / output %d / total %d (%d unknown)", "累計トークン：入力 %d / 出力 %d / 合計 %d（不明 %d 回）"), tally.InputTokens, tally.OutputTokens, tally.TotalTokens, unknown))
	a.line(fmt.Sprintf(a.tr("缓存读取 %d / 写入 %d（其中 1h %d）", "Cache read %d / write %d (1h %d)", "キャッシュ読込 %d / 書込 %d（1h %d）"), tally.CacheReadTokens, tally.CacheWriteTokens, tally.CacheWrite1hTokens))
	a.line(fmt.Sprintf(a.tr("已计价部分 ≈US$%.8f · %d 次费用未知", "Priced usage ≈US$%.8f · %d unpriced", "推定費用 ≈US$%.8f · 料金不明 %d 件"), total, unpriced))
}

func splitWords(s string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote rune
	escaped, started := false, false
	for _, r := range s {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
			started = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			started = true
		case r == ' ' || r == '\t':
			if started {
				args = append(args, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if escaped || quote != 0 {
		return nil, errors.New("unfinished quote or escape")
	}
	if started {
		args = append(args, word.String())
	}
	return args, nil
}
func count(s string) (int, error) {
	n, e := strconv.Atoi(s)
	if e != nil || n < 1 {
		return 0, errors.New("expected a positive number")
	}
	return n, nil
}
func (a *app) chooseSession(title, query string) (store.Session, bool) {
	if a.editor == nil {
		return store.Session{}, false
	}
	sessions, err := a.history.List(query)
	if err != nil {
		a.problem(err)
		return store.Session{}, false
	}
	if len(sessions) == 0 {
		a.line(a.tr("没有匹配会话。", "No matching sessions.", "該当する会話はありません。"))
		return store.Session{}, false
	}
	options := make([]string, len(sessions))
	for i, s := range sessions {
		options[i] = s.ID[:min(12, len(s.ID))] + " · " + s.Name + " · " + s.Model
	}
	idx, err := a.editor.Select(title, options)
	if err != nil || idx < 0 {
		return store.Session{}, false
	}
	selected, err := a.history.Load(sessions[idx].ID)
	if err != nil {
		a.problem(err)
		return store.Session{}, false
	}
	return selected, true
}

func (a *app) command(msg string) bool {
	words, err := splitWords(msg)
	if err != nil {
		a.problem(err)
		return true
	}
	if len(words) == 0 {
		return true
	}
	args := words[1:]
	var e error
	bad := func() {
		a.line(a.tr("命令或参数不正确，请查看 /help。", "Unknown command or invalid arguments. See /help.", "コマンドまたは引数が不正です。/help を確認してください。"))
	}
	command := strings.ToLower(words[0])
	if a.editor != nil {
		var ok bool
		args, ok = a.commandOptions(command, args)
		if !ok {
			return true
		}
	}
	switch command {
	case "/exit":
		if len(args) == 0 {
			return false
		}
		bad()
	case "/model":
		var model string
		var ok bool
		switch len(args) {
		case 0:
			model, ok = a.chooseModel()
		case 1:
			model, e = a.cfg.ResolveModel(args[0])
			ok = e == nil
			a.problem(e)
		default:
			bad()
		}
		if ok {
			a.problem(a.selectModel(model))
		}
	case "/new":
		name := strings.Join(args, " ")
		if name == "" {
			name = a.tr("未命名", "Untitled", "無題")
		}
		s := a.history.New(name, a.session.Model)
		if e := a.history.State(&s); e != nil {
			a.problem(e)
			break
		}
		a.session = s
		a.draft = nil
		if f, ok := a.out.(*os.File); ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
			fmt.Fprint(a.out, "\x1b[2J\x1b[H")
			a.welcome()
		}
		a.line(s.ID + " · " + s.Name)
	case "/session", "/resume", "/switch":
		var s store.Session
		var ok bool
		if len(args) == 0 {
			s, ok = a.chooseSession(a.tr("选择会话", "Choose a session", "会話を選択"), "")
		} else if len(args) == 1 {
			s, e = a.history.Load(args[0])
			ok = e == nil
			if e != nil {
				a.problem(e)
			}
		} else {
			bad()
			break
		}
		if !ok {
			break
		}
		a.openSession(s)
	case "/history", "/search":
		sessions, e := a.history.List(strings.Join(args, " "))
		if e != nil {
			a.problem(e)
			break
		}
		if len(sessions) == 0 {
			a.line(a.tr("没有匹配会话。", "No matching sessions.", "該当する会話はありません。"))
		}
		for _, s := range sessions {
			a.line(s.ID[:min(len(s.ID), 12)] + " · " + s.Name)
		}
	case "/rename":
		if len(args) < 2 {
			bad()
			break
		}
		s, e := a.history.Load(args[0])
		if e != nil {
			a.problem(e)
			break
		}
		s.Name = strings.Join(args[1:], " ")
		if e = a.history.State(&s); e != nil {
			a.problem(e)
			break
		}
		if a.session.ID == s.ID {
			a.session.Name = s.Name
		}
		a.line(s.Name)
	case "/delete":
		var s store.Session
		var ok bool
		if len(args) == 0 {
			s, ok = a.chooseSession(a.tr("选择要删除的会话", "Choose a session to delete", "削除する会話を選択"), "")
		} else if len(args) == 1 {
			s, e = a.history.Load(args[0])
			ok = e == nil
			if e != nil {
				a.problem(e)
			}
		} else {
			bad()
			break
		}
		if !ok {
			break
		}
		if a.editor != nil && !a.confirm(a.tr("删除会话 ", "Delete session ", "会話を削除 ")+s.Name+"?", a.tr("删除", "Delete", "削除")) {
			break
		}
		if e = a.history.Delete(s.ID); e != nil {
			a.problem(e)
			break
		}
		if a.session.ID == s.ID {
			a.session = a.history.New(a.tr("未命名", "Untitled", "無題"), a.session.Model)
			a.draft = nil
		}
		a.line(a.tr("已删除", "Deleted", "削除しました"))
	case "/clear":
		if len(args) != 0 {
			bad()
			break
		}
		next := a.session
		next.ContextStart = len(next.Turns)
		if e := a.history.State(&next); e != nil {
			a.problem(e)
			break
		}
		a.session = next
		a.line(a.tr("已清空模型上下文。", "Model context cleared.", "モデルに送る文脈を消去しました。"))
	case "/show":
		n := 5
		if len(args) > 1 {
			bad()
			break
		}
		if len(args) == 1 {
			if n, err = count(args[0]); err != nil {
				a.problem(err)
				break
			}
		}
		start := max(len(a.session.Turns)-n, 0)
		for i, t := range a.session.Turns[start:] {
			a.line(fmt.Sprintf("#%d · %s · %s · %s", start+i+1, t.Timestamp, t.Model, t.Status))
			if a.replySize != nil {
				fmt.Fprint(a.out, "❯ ")
			}
			fmt.Fprintln(a.out, clean(t.User))
			for j, img := range t.Attachments {
				a.line(fmt.Sprintf("  #%d %s · %d×%d · %d B", j+1, img.Name, img.Width, img.Height, img.Size))
			}
			if a.replySize != nil {
				a.accent("✦ hoshi")
			}
			a.renderReply(t.Assistant)
		}
	case "/tokens":
		if len(args) != 0 {
			bad()
			break
		}
		a.tokens(nil, "", 0)
	case "/export":
		if len(args) > 1 {
			bad()
			break
		}
		p := "hanashi-" + a.session.ID[:min(len(a.session.ID), 12)] + ".md"
		if len(args) == 1 {
			p = expandPath(args[0])
		}
		if e := a.history.Export(a.session, p); e != nil {
			a.problem(e)
		} else {
			a.line(p)
		}
	case "/image":
		a.imageCommand(args)
	case "/editor":
		a.editMessage(strings.Join(args, " "))
	case "/lang":
		if len(args) == 0 {
			a.line(a.lang + " · zh 简体中文 / en English / ja 日本語")
		} else if len(args) == 1 && (args[0] == "zh" || args[0] == "en" || args[0] == "ja") {
			a.lang = args[0]
			a.problem(a.prefs.SaveLanguage(a.lang))
			a.line(a.tr("已切换为简体中文。", "Switched to English.", "日本語に切り替えました。"))
		} else {
			bad()
		}
	case "/think":
		if len(args) == 1 && chat.Thinking(args[0]).Valid() {
			a.cfg.Thinking = chat.Thinking(args[0])
			a.problem(a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
				p.Thinking = args[0]
				return nil
			}))
		} else if len(args) != 0 {
			a.line(a.tr("用法：/think [on|off|auto]", "Usage: /think [on|off|auto]", "使い方：/think [on|off|auto]"))
			break
		}
		a.showThinking()
		if len(args) == 1 {
			a.showModel()
		}
	case "/config":
		if len(args) != 0 {
			bad()
			break
		}
		a.showModel()
		a.showThinking()
		if a.cfg.Provider == "openai" {
			a.line(a.cfg.Endpoint)
			a.line("response_timeout=" + a.cfg.ResponseTimeout.String())
		} else {
			a.line("AWS Region: " + a.cfg.Region + " · Profile: " + a.cfg.Profile)
		}
		a.line(fmt.Sprintf("max_input_tokens=%d · max_output_tokens=%d · history=%t · save_images=%t · lang=%s", a.cfg.MaxInput, a.cfg.MaxOutput, a.cfg.History, a.cfg.SaveImages, a.lang))
	case "/help", "/":
		a.line("/model [ID] · /session [ID] · /new [name] · /history [query] · /resume [ID]\n/show [n] · /rename [ID [name]] · /delete [ID] · /clear · /tokens\n/image [path|paste|list|drop|reuse] · /export [path] · /config · /lang [zh|en|ja] · /exit\n/think [on|off|auto]")
		a.line(a.tr("Enter 发送 · Esc+Enter 换行 · Ctrl+G 粘贴图片 · Backspace/Delete 删除占位符 · Ctrl+X 再 Ctrl+E 展开粘贴文本 · Ctrl+R 查输入历史", "Enter send · Esc+Enter newline · Ctrl+G paste image · Backspace/Delete remove chip · Ctrl+X then Ctrl+E expand pasted text · Ctrl+R search input history", "Enter 送信 · Esc+Enter 改行 · Ctrl+G 画像貼り付け · Backspace/Delete マーカー削除 · Ctrl+X の後 Ctrl+E で貼り付けを展開 · Ctrl+R 入力履歴検索"))
		a.line("/editor [text] · $VISUAL / $EDITOR")
		if a.editor != nil && len(args) == 0 {
			return a.commandMenu()
		}
	default:
		bad()
	}
	return true
}
func expandPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, e := os.UserHomeDir(); e == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
func (a *app) imageCommand(args []string) {
	if len(args) == 0 || len(args) == 1 && args[0] == "list" {
		found := false
		for i, p := range a.draft {
			if p.Image != nil {
				found = true
				a.line(fmt.Sprintf("#%d %s · %d×%d · %.1f KiB", i+1, p.Image.Name, p.Image.Width, p.Image.Height, float64(len(p.Image.Data))/1024))
			}
		}
		if !found {
			a.line(a.tr("没有待发送图片。", "No pending images.", "添付画像はありません。"))
		}
		return
	}
	if args[0] == "drop" && len(args) <= 2 {
		if len(args) == 2 && args[1] == "all" {
			a.draft = slices.DeleteFunc(a.draft, func(p terminal.Part) bool { return p.Image != nil })
			return
		}
		index := len(a.draft)
		for len(args) == 1 && index > 0 && a.draft[index-1].Image == nil {
			index--
		}
		var e error
		if len(args) == 2 {
			index, e = count(args[1])
		}
		if e != nil || index < 1 || index > len(a.draft) || a.draft[index-1].Image == nil {
			a.problem(errors.New("invalid image number"))
			return
		}
		a.draft = append(a.draft[:index-1], a.draft[index:]...)
		return
	}
	if a.textOnly() {
		a.problem(a.imageBlocked())
		return
	}
	var img chat.Image
	var e error
	switch {
	case len(args) == 1 && args[0] == "paste":
		img, e = a.paste()
	case len(args) == 3 && args[0] == "reuse":
		var t, i int
		if t, e = count(args[1]); e == nil {
			i, e = count(args[2])
		}
		var path string
		if e == nil {
			path, e = a.history.Attachment(a.session, t, i)
		}
		if e == nil {
			img, e = images.Read(path, a.cfg.MaxEdge, a.cfg.MaxBytes)
		}
	case len(args) == 2 && args[0] == "file":
		img, e = images.Read(expandPath(args[1]), a.cfg.MaxEdge, a.cfg.MaxBytes)
	case len(args) == 1:
		img, e = images.Read(expandPath(args[0]), a.cfg.MaxEdge, a.cfg.MaxBytes)
	default:
		e = errors.New("usage: /image <path> | paste | list | drop [number|all] | reuse <turn> <number>")
	}
	if e != nil {
		a.problem(e)
		return
	}
	size := len(img.Data)
	for _, p := range a.draft {
		if p.Image != nil {
			size += len(p.Image.Data)
		}
	}
	if len(a.draft) >= 20 || size > 15_000_000 {
		a.problem(errors.New("image attachment limit exceeded"))
		return
	}
	a.draft = append(a.draft, terminal.Part{Image: &img})
}

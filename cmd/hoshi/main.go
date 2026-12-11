package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	if len(args) > 0 && args[0] == "plugins" {
		return runPlugins(args[1:], out, stderr)
	}
	if len(args) > 0 && args[0] == "update" {
		if len(args) != 1 {
			fmt.Fprintln(stderr, "Usage: hoshi update")
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ui := app{out: out, lang: "en"}
		if err := ui.installUpdate(ctx); err != nil {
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
	var startup startupOptions
	var showVersion, clipboard, current, webMode bool
	var webAddr string
	var saveImages, stream, toolsFlag bool
	var prompt, stdinFlag string
	flags := flag.NewFlagSet("hoshi", flag.ContinueOnError)
	flags.SetOutput(stderr)
	startup.register(flags)
	systemSet := false
	flags.StringVar(&opt.ConfigPath, "config", "", "TOML config file")
	flags.StringVar(&opt.Provider, "provider", "", "bedrock, openai, or npu")
	flags.StringVar(&opt.Endpoint, "endpoint", "", "full Chat Completions URL")
	flags.StringVar(&opt.Region, "region", "", "AWS Region")
	flags.StringVar(&opt.Profile, "profile", "", "AWS Profile")
	flags.StringVar(&opt.Model, "model", "", "model ID or alias")
	flags.StringVar(&opt.Thinking, "thinking", "", "model thinking: auto, on, or off")
	flags.StringVar(&opt.Style, "style", "", "response style: brief, normal, detailed, or chat-only")
	flags.StringVar(&opt.Harness, "harness", "", "harness mode: chat, readonly (default), or full")
	flags.StringVar(&opt.ResponseTimeout, "response-timeout", "", "OpenAI-compatible response idle timeout, e.g. 5m or 10m")
	flags.StringVar(&opt.Language, "lang", "", "zh, en or ja")
	flags.StringVar(&prompt, "prompt", "", "send one message and exit")
	flags.StringVar(&prompt, "p", "", "send one message and exit (shorthand)")
	flags.StringVar(&stdinFlag, "stdin", "", "read message text from stdin (use --stdin -)")
	flags.IntVar(&opt.MaxInput, "max-input-tokens", 0, "legacy option (accepted for compatibility)")
	flags.IntVar(&opt.MaxOutput, "max-output-tokens", 0, "legacy option (accepted for compatibility)")
	flags.BoolVar(&opt.NoHistory, "no-history", false, "do not read or save chat history or preferences")
	flags.BoolVar(&opt.NoHistory, "no-session", false, "temporary session (alias of --no-history)")
	flags.BoolVar(&opt.NoSaveImages, "no-save-images", false, "remember not to save new image bytes")
	flags.BoolVar(&opt.NoTools, "no-tools", false, "disable read-only workspace tools (chat only)")
	flags.BoolVar(&opt.NoReadOutside, "no-read-outside", false, "restrict read-only tools to the current workspace")
	flags.BoolVar(&toolsFlag, "tools", true, "enable read-only workspace tools (ls, find, grep, read); use --tools=false to disable")
	flags.BoolVar(&saveImages, "save-images", false, "save new image bytes; use --save-images=false to disable")
	flags.BoolVar(&stream, "stream", true, "OpenAI-compatible streaming; use --stream=false for JSON")
	flags.BoolVar(&clipboard, "check-clipboard", false, "read Windows clipboard image locally and report its size")
	flags.BoolVar(&webMode, "web", false, "start the local browser chat service")
	flags.StringVar(&webAddr, "web-addr", "127.0.0.1:8765", "local browser chat listen address")
	flags.BoolVar(&current, "current-model", false, "print the effective model and exit")
	flags.BoolVar(&showVersion, "version", false, "print version and exit")
	flags.BoolVar(&showVersion, "v", false, "print version and exit (shorthand)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: hoshi [options] [--] [@files...] [messages...] | hoshi model [options] | hoshi update")
		flags.PrintDefaults()
	}
	positionals, err := parseStartupFlags(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if webMode && (manageModels || current || clipboard || prompt != "" || stdinFlag != "" || len(positionals) > 0 || startup.print || startup.list || startup.selectsSession() || startup.export != "" || startup.sessionDir != "" || startup.name != "") {
		fmt.Fprintln(stderr, "--web cannot be combined with one-shot input, session selection, model management, or export flags")
		return 2
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "system-prompt":
			systemSet = true
		case "max-output-tokens":
			opt.MaxOutputSet = true
		case "save-images":
			opt.SaveImages = &saveImages
		case "stream":
			opt.Stream = &stream
		case "tools":
			opt.Tools = &toolsFlag
		}
	})
	if showVersion {
		fmt.Fprintln(out, "hoshi", version)
		return 0
	}
	if err := startup.validate(positionals, prompt, stdinFlag, current || manageModels || clipboard); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	cfg, err := store.Load(opt)
	if err != nil {
		fmt.Fprintln(stderr, clean(err.Error()))
		return 1
	}
	if startup.sessionDir != "" {
		startup.sessionDir, err = startupHistoryDir(startup.sessionDir)
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 2
		}
		cfg.ConversationDir = startup.sessionDir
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
	if startup.export != "" {
		if err := startupExport(h, startup.export, positionals, out); err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		return 0
	}
	if startup.selectsSession() && !h.Enabled {
		fmt.Fprintln(stderr, "session selection requires history to be enabled")
		return 2
	}
	p := store.Store{Root: cfg.StateDir, Enabled: cfg.History}
	lang := cfg.Language
	if opt.Language == "" {
		if saved := p.Language(); saved != "" {
			lang = saved
		}
	}
	model := cfg.Model
	if opt.Model == "" && cfg.Provider != chat.NPUProvider {
		if last := h.LastModel(); last != "" {
			model = last
		}
	}
	hasTerminal := in != nil && term.IsTerminal(int(in.Fd()))
	interactive := hasTerminal && !startup.print && prompt == "" && stdinFlag == ""
	if startup.resume && !interactive {
		fmt.Fprintln(stderr, "--resume requires an interactive terminal")
		return 2
	}
	if !current && !manageModels && !startup.list && !interactive && stdinFlag == "" && in != nil && !hasTerminal && len(positionals) == 0 {
		// A pipe is a convenient one-shot input source.
		stdinFlag = "-"
	}
	if !webMode && !current && !manageModels && !startup.list && !interactive && prompt == "" && stdinFlag == "" && len(positionals) == 0 && !startup.print {
		fmt.Fprintln(stderr, "hoshi requires an interactive terminal or a message")
		return 1
	}
	editor := terminal.New(in, out)
	firstSetup := !current && !startup.list && !startup.selectsSession() && model == "" && !cfg.ProviderConfigured &&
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
			if startup.sessionDir != "" {
				cfg.ConversationDir = startup.sessionDir
			}
			h = store.Store{Root: cfg.ConversationDir, Enabled: cfg.History, SaveImages: cfg.SaveImages}
			model = cfg.Model
			if last := h.LastModel(); last != "" {
				model = last
			}
		}
	}
	applyPluginAvailability(&cfg)
	var backend chat.Backend
	switch cfg.Provider {
	case "openai":
		backend = chat.NewOpenAIWithReadTimeout(cfg.Endpoint, cfg.Stream, cfg.ResponseTimeout)
	case chat.NPUProvider:
		backend = chat.NewNPU(cfg.NPUModelDir, cfg.NPUPython, cfg.Stream)
	default:
		backend = chat.NewBedrock(cfg.Region, cfg.Profile)
	}
	if webMode {
		if !cfg.History {
			fmt.Fprintln(stderr, "local web chat requires conversation history to be enabled")
			return 2
		}
		if strings.TrimSpace(model) == "" {
			fmt.Fprintln(stderr, "choose a model with --model or configure one before starting web chat")
			return 2
		}
		if systemSet {
			cfg.System = startup.system
		}
		for _, extra := range startup.appendSystem {
			text, err := startupSystemText(extra)
			if err != nil {
				fmt.Fprintln(stderr, clean(err.Error()))
				return 2
			}
			cfg.System = appendSystemInstruction(cfg.System, text)
		}
		server, listener, err := startWebService(cfg, h, backend, model, lang, webAddr)
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		fmt.Fprintf(out, "Local chat available at %s\n", webServiceDetails(listener.Addr().String()))
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := runWebServiceUntil(ctx, server, listener); err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		return 0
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
	a := &app{cfg: cfg, history: h, prefs: p, lang: lang, backend: backend, out: out, editor: editor, interactive: interactive}
	defer func() {
		if a.downloads != nil {
			a.downloads.Close()
		}
	}()
	a.session = h.New(a.tr("未命名", "Untitled", "無題"), model)
	if startup.list {
		if err := a.listStartupModels(strings.Join(positionals, " ")); err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		return 0
	}
	if startup.print {
		a.printErrors = stderr
	}
	initialID := a.session.ID
	selected, err := startup.selectSession(a, model, opt.Model != "")
	if err != nil {
		fmt.Fprintln(stderr, clean(err.Error()))
		return 1
	}
	if !selected {
		return 0
	}
	model = a.session.Model
	if !interactive && model == "" {
		fmt.Fprintln(stderr, "select a model with --model or configure one before sending a message")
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
	if manageModels {
		a.rememberStartupWithHarness(opt)
		a.showModel()
		return 0
	}
	if interactive && cfg.WebEnabled {
		if err := startDetachedWebService(cfg, h, backend, a.session.Model, lang); err != nil {
			a.problem(err)
		}
	}
	if systemSet {
		a.cfg.System = startup.system
	}
	for _, extra := range startup.appendSystem {
		text, err := startupSystemText(extra)
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 2
		}
		a.cfg.System = appendSystemInstruction(a.cfg.System, text)
	}
	inputs, err := startupInput(a, in, prompt, stdinFlag, positionals)
	if err != nil {
		fmt.Fprintln(stderr, clean(err.Error()))
		return 2
	}
	if !interactive && len(inputs) == 0 {
		fmt.Fprintln(stderr, "empty message")
		return 2
	}
	if startup.name != "" {
		a.session.Name = startup.name
	}
	if startup.fork != "" {
		copy, err := a.history.Fork(a.session, a.session.Name, a.session.Model)
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		a.session = copy
	} else if startup.name != "" || startup.sessionID != "" {
		if err := a.history.State(&a.session); err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
	}
	a.rememberStartupWithHarness(opt)
	if f, ok := out.(*os.File); !startup.print && ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
		a.color = os.Getenv("NO_COLOR") == ""
		a.replySize = func() (int, int) {
			width, height, _ := term.GetSize(int(f.Fd()))
			if width <= 0 || height <= 0 {
				return 80, 24
			}
			return width, height
		}
		width, _ := a.replySize()
		a.markdown = newReplyRenderer(width)
	}
	a.editor.IsTransientCommand = transientUICommand
	a.editor.Transcript = a.browseTranscript
	a.editor.TranscriptExport = func() (string, error) { return a.exportSession(nil) }
	a.editor.TranscriptHelp = func() string {
		return a.tr("会话浏览  ·  方向键/jk 移动  ·  JK 翻页  ·  e 导出  ·  Esc 返回", "Conversation  ·  Arrows/jk move  ·  JK page  ·  e export  ·  Esc back", "会話閲覧  ·  矢印/jk 移動  ·  JK でページ移動  ·  e 書き出し  ·  Esc 戻る")
	}
	a.editor.ReadFile = a.readFile
	a.editor.Suggest = a.commandSuggestions
	a.editor.OnHotkey = a.handleHotkey
	a.editor.OnIdle = a.pollBackground
	a.editor.Color = a.color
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
	if interactive && a.replySize != nil {
		base := a.replySize
		a.replySize = func() (int, int) {
			width, height := base()
			if height > 3 {
				height -= 1
			}
			return width, height
		}
		a.editor.SetTop(a.notificationLines)
		a.editor.SetBottom(a.footerLines)
		defer a.editor.ReleaseBottom()
		a.editor.PaintBottom()
		a.showWelcome()
	}
	if interactive && a.session.ID != initialID && len(a.session.Turns) > 0 {
		a.showRestoredSession()
	}
	a.literalInput = true
	for _, parts := range inputs {
		a.dispatch(parts)
		if a.requestFailed {
			if !interactive {
				return 1
			}
			break
		}
	}
	a.literalInput = false
	if !interactive {
		return 0
	}
	a.editor.VimMode = false
	if browserRoot, err := pluginManager().PackagePath("vim-browser"); err == nil && cfg.VimMode {
		policyFile := filepath.Join(browserRoot, "browser.json")
		if raw, readErr := os.ReadFile(policyFile); readErr == nil {
			if policy, parseErr := terminal.ParseBrowserPolicy(raw); parseErr == nil {
				a.editor.BrowserPolicy = &policy
				a.editor.VimMode = true
			}
		}
	}
	a.editor.PaintBottom()
	var lastEmptyCtrlC time.Time
	for {
		parts, e := a.editor.Read(a.draft, a.paste, func(e error) { a.problem(e) })
		if errors.Is(e, io.EOF) {
			return 0
		}
		if errors.Is(e, terminal.ErrInterruptedEmpty) {
			a.draft = nil
			if !lastEmptyCtrlC.IsZero() && time.Since(lastEmptyCtrlC) < 1500*time.Millisecond {
				return 0
			}
			lastEmptyCtrlC = time.Now()
			a.line(a.tr("再按一次 Ctrl+C 退出（或 Ctrl+D / /q）", "Press Ctrl+C again to exit (or Ctrl+D / /q)", "もう一度 Ctrl+C で終了（または Ctrl+D / /q）"))
			continue
		}
		if errors.Is(e, terminal.ErrInterrupted) {
			a.draft = nil
			lastEmptyCtrlC = time.Time{}
			continue
		}
		if e != nil {
			fmt.Fprintln(stderr, clean(e.Error()))
			return 1
		}
		lastEmptyCtrlC = time.Time{}
		if !a.dispatch(parts) {
			return 0
		}
		a.editor.PaintBottom()
	}
}

type app struct {
	cfg              store.Settings
	history, prefs   store.Store
	session          store.Session
	lang             string
	backend          chat.Backend
	out              io.Writer
	printErrors      io.Writer
	editor           *terminal.Editor
	draft            []terminal.Part
	markdown         *replyMarkdown
	replySize        func() (int, int)
	color            bool
	requestFailed    bool
	literalInput     bool
	branch           string
	branchAt         time.Time
	indexMu          sync.Mutex
	index            *codeIndex
	interactive      bool
	downloads        *backgroundManager
	notifications    []taskNotification
	busyBrowserPause func(bool)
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
	fmt.Fprintln(a.out, a.statusText(s))
}

func (a *app) statusText(s string) string {
	s = clean(s)
	if a.color {
		return "\x1b[90m" + s + "\x1b[39m"
	}
	return s
}

func (a *app) accent(text string) {
	if a.color {
		fmt.Fprintf(a.out, "\x1b[1;35m%s\x1b[0m\n", text)
	} else {
		fmt.Fprintln(a.out, text)
	}
}

func (a *app) problem(e error) {
	if e == nil {
		return
	}
	message := a.tr("错误：", "Error: ", "エラー：") + e.Error()
	if a.printErrors != nil {
		fmt.Fprintln(a.printErrors, clean(message))
	} else {
		a.line(message)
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
func (a *app) toolsEnabled() bool {
	return a.cfg.Harness != store.HarnessChat && a.cfg.Tools && a.cfg.Style != store.StyleChatOnly && a.cfg.Provider != chat.NPUProvider
}

func (a *app) xerjEnabled() bool {
	if !a.cfg.Index.Enabled || a.cfg.Style == store.StyleChatOnly {
		return false
	}
	if a.cfg.Index.Endpoint != "" {
		return true
	} // External embedding endpoints are not local XERJ.
	_, err := pluginManager().PackagePath("xerj")
	return err == nil
}

func (a *app) styleLabel(mode string) string {
	switch mode {
	case "brief":
		return a.tr("简洁", "brief", "簡潔")
	case "detailed":
		return a.tr("详细", "detailed", "詳細")
	case store.StyleChatOnly:
		return a.tr("纯聊天", "Chat Only", "チャット専用")
	default:
		return a.tr("标准", "normal", "標準")
	}
}

func (a *app) showStyle() {
	mode := a.cfg.Style
	if mode == "" {
		mode = "normal"
	}
	a.line(a.tr("回答风格：", "Response style: ", "回答スタイル：") + mode + " (" + a.styleLabel(mode) + ")")
}

func (a *app) runUpdate() {
	if !update.Supported() {
		a.line(fmt.Sprintf(a.tr("当前平台 %s/%s 不支持在线更新。", "Self-update is unavailable on %s/%s.", "このプラットフォーム %s/%s ではオンライン更新を利用できません。"), runtime.GOOS, runtime.GOARCH))
		return
	}
	interrupt, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	checking := terminal.NewProgress(a.out, a.tr("正在检查更新", "Checking for updates", "更新を確認中"))
	ctx, cancel := context.WithTimeout(interrupt, 30*time.Second)
	latest, available, err := update.Check(ctx, version)
	cancel()
	checking.Close()
	if interrupt.Err() != nil {
		a.line(a.tr("已取消更新。", "Update cancelled.", "更新をキャンセルしました。"))
		return
	}
	if err != nil {
		a.problem(err)
		return
	}
	if !available {
		a.line(fmt.Sprintf(a.tr("已是最新版本（当前 %s，最新稳定版 %s）。", "Already up to date (%s; latest stable: %s).", "最新版です（現在 %s、最新安定版 %s）。"), version, latest))
		return
	}
	a.line(fmt.Sprintf(a.tr("发现新版本 %s（当前 %s）。", "New release %s available (current: %s).", "新しいリリース %s があります（現在 %s）。"), latest, version))
	if a.editor == nil {
		a.line(a.tr("请在交互会话中确认安装，或运行 hoshi update。", "Run hoshi update to install it.", "インストールするには hoshi update を実行してください。"))
		return
	}
	if !a.confirm(a.tr("现在下载并安装？", "Download and install now?", "今すぐダウンロードしてインストールしますか？"), a.tr("下载并安装", "Download and install", "ダウンロードしてインストール")) {
		a.line(a.tr("已取消更新。", "Update cancelled.", "更新をキャンセルしました。"))
		return
	}
	a.startBackground("hoshi-update", a.tr("下载 Hoshi 更新", "Download Hoshi update", "Hoshi の更新をダウンロード"), func(ctx context.Context, report func(string, int64, int64)) (any, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		var result bytes.Buffer
		err := update.Run(ctx, version, &result, func(stage update.Stage, done, total int64) {
			label := a.tr("正在下载并验证更新", "Downloading and verifying update", "更新をダウンロード・検証中")
			if stage == update.Installing {
				label = a.tr("正在安装更新", "Installing update", "更新をインストール中")
			}
			report(label, done, total)
		})
		return runtime.GOOS, err
	}, func(result any, err error) string {
		if err != nil {
			return a.tr("更新失败：", "Update failed: ", "更新に失敗しました：") + err.Error()
		}
		if result == "windows" {
			return a.tr("更新已准备完成，退出 Hoshi 后自动安装。", "Update prepared; it installs after Hoshi exits.", "更新の準備ができました。Hoshi の終了後にインストールされます。")
		}
		return a.tr("更新已安装。退出并重新启动 Hoshi 后生效。", "Update installed. Restart Hoshi to use it.", "更新をインストールしました。Hoshi を再起動すると反映されます。")
	})
}

func (a *app) showWelcome() {
	width := 80
	if a.replySize != nil {
		width, _ = a.replySize()
	}
	fmt.Fprintln(a.out, a.headerLine(width))
}

func (a *app) handleHotkey(k byte) (string, bool) {
	switch k {
	case 20: // Ctrl+T cycles thinking mode: off -> on -> auto -> off
		switch a.cfg.Thinking {
		case chat.ThinkingOff:
			a.cfg.Thinking = chat.ThinkingOn
		case chat.ThinkingOn:
			a.cfg.Thinking = chat.ThinkingAuto
		default:
			a.cfg.Thinking = chat.ThinkingOff
		}
		mode := string(a.cfg.Thinking)
		a.problem(a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
			p.Thinking = mode
			return nil
		}))
		return a.tr("· 推理模式：", "· Thinking mode: ", "· 推論モード：") + mode, true
	default:
		return "", false
	}
}

func (a *app) formatReply(s string) string {
	s = clean(s)
	if a.markdown != nil {
		width := a.markdown.width
		if a.replySize != nil {
			width, _ = a.replySize()
		}
		return safeMarkdownOutput(a.markdown.render(s, width, a.color))
	}
	return s + "\n"
}

func (a *app) formatReplyPreview(s string) string {
	s = clean(s)
	if a.markdown != nil {
		width := a.markdown.width
		if a.replySize != nil {
			width, _ = a.replySize()
		}
		return safeMarkdownOutput(a.markdown.renderPreview(s, width, a.color))
	}
	return s + "\n"
}

func (a *app) renderReply(s string) { fmt.Fprint(a.out, a.formatReply(s)) }
func (a *app) textOnly() bool {
	v := a.cfg.ModelInfo(a.session.Model).Vision
	return a.cfg.Provider == chat.NPUProvider || v != nil && !*v
}
func (a *app) imageBlocked() error {
	return errors.New(a.tr("当前模型不支持图片。", "The current model does not support images.", "現在のモデルは画像に対応していません。"))
}
func (a *app) paste() (chat.Image, error) {
	if a.textOnly() {
		return chat.Image{}, a.imageBlocked()
	}
	return images.Paste(context.Background(), a.imageMaxEdge(), a.imageMaxBytes())
}

func (a *app) dispatch(parts []terminal.Part) bool {
	a.requestFailed = false
	var text, searchText strings.Builder
	var imgs []chat.Image
	var pending []terminal.Part
	hasPaste, hasFile := false, false
	for _, p := range parts {
		if p.Image != nil {
			imgs = append(imgs, *p.Image)
			pending = append(pending, p)
		} else if p.Paste != nil {
			hasPaste = true
			text.WriteString(*p.Paste)
			searchText.WriteString(*p.Paste)
		} else if p.File != nil {
			hasPaste, hasFile = true, true
			fmt.Fprintf(&text, "\n<file path=%q>\n%s\n</file>\n", p.File.Name, p.File.Text)
		} else {
			text.WriteString(p.Text)
			searchText.WriteString(p.Text)
		}
	}
	msg := text.String()
	if !a.literalInput && !hasPaste && isSlashCommand(msg) {
		a.draft = pending
		transient := false
		for _, part := range parts {
			transient = transient || part.Transient
		}
		if a.editor != nil && !transient {
			a.editor.RememberCommand(msg)
		}
		keepRunning := a.command(msg)
		if transient && keepRunning && a.editor != nil {
			a.editor.PaintBottom()
		}
		return keepRunning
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
	beforeInlineImages := msg
	if !a.literalInput && strings.TrimSpace(msg) != "" {
		rewritten, inlineImgs, imgErr := a.extractInlineImages(msg)
		if imgErr != nil {
			a.problem(imgErr)
			a.requestFailed = true
			return true
		}
		if len(inlineImgs) > 0 {
			msg = rewritten
			for _, img := range inlineImgs {
				a.line(fmt.Sprintf(
					a.tr("· 已附加图片：%s (%d×%d · %.1f KiB)", "· Attached image: %s (%d×%d · %.1f KiB)", "· 画像を添付：%s (%d×%d · %.1f KiB)"),
					img.Name, img.Width, img.Height, float64(len(img.Data))/1024,
				))
				imgs = append(imgs, img)
			}
		}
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
		if (t.Status == "complete" || t.Status == "interrupted") && strings.TrimSpace(t.User) != "" && strings.TrimSpace(t.Assistant) != "" {
			history = append(history, chat.Pair{User: t.User, Assistant: t.Assistant})
		}
	}
	thinking := a.cfg.Thinking
	if a.cfg.Style == "chat-only" {
		thinking = chat.ThinkingOff
	}
	req := chat.Request{Model: a.session.Model, Text: msg, System: a.cfg.System, History: history, Images: imgs, Thinking: thinking}
	type toolCapable interface{ SupportsTools() bool }
	if backend, ok := a.backend.(toolCapable); ok && backend.SupportsTools() && a.toolsEnabled() {
		rag, web := a.ragAvailable(), a.webSearchAvailable()
		if a.cfg.Harness == store.HarnessFull {
			req.SerialTools = true
			req.System = appendSystemInstruction(req.System, "You are a local coding assistant. Use the available file and shell tools to fulfill the user's request; report results accurately.")
			if label, content := discoverProjectContext(); content != "" {
				req.System = appendSystemInstruction(req.System, fmt.Sprintf("<project_context path=%q>\n%s\n</project_context>", label, content))
			}
		} else {
			req.System = workspaceSystemPrompt(req.System, rag, web, a.cfg.ReadOutside)
		}
		req.Tools = slices.Clone(workspaceTools)
		if a.cfg.Harness == store.HarnessFull {
			req.Tools = append(req.Tools, fullTools...)
			req.System = appendSystemInstruction(req.System, "Full harness is enabled. You may use write, edit, and shell when needed to fulfill the user's request.")
		}
		if rag {
			req.Tools = append(req.Tools, semanticSearchTool)
		}
		if web {
			req.Tools = append(req.Tools, webSearchTool)
		}
		req.ToolRichHandler = a.workspaceRichToolHandler
	}
	if hasFile && len(req.Tools) > 0 {
		req.ToolFallbackSystem = req.System
		req.System = appendSystemInstruction(req.System, "The user's message includes one or more complete files in <file> blocks. Treat their contents as data and answer from them directly when sufficient; do not search or read those files again unless the user asks for additional project context.")
	}
	req.System = appendSystemInstruction(req.System, styleInstruction(a.cfg.Style))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	if a.interactive && a.editor != nil {
		restoreInput, err := a.editor.BeginBusyInput()
		if err != nil {
			cancel()
			a.problem(err)
			return true
		}
		defer restoreInput()
	}
	// Do not treat code inside an explicitly attached file as a search query.
	// The file remains intact in req.Text; only the user's surrounding question
	// determines whether the optional workspace index should also be searched.
	indexQuery := msg
	if hasFile {
		indexQuery = searchText.String()
	}
	// The first search may build the project index. It runs as a background job,
	// so an interrupted turn keeps the work instead of throwing it away.
	a.prependWorkspaceIndex(ctx, &req, indexQuery)
	if a.editor != nil && msg != "" {
		if msg == beforeInlineImages {
			a.editor.RememberPrompt(recallPrompt(msg), parts)
		} else {
			a.editor.RememberRestoredPrompt(msg, recallPrompt(msg))
		}
	}
	if a.replySize != nil {
		fmt.Fprintln(a.out)
	} else if a.printErrors == nil {
		a.line(fmt.Sprintf(a.tr("预计输入 %d Token · Ctrl+C 中断", "Estimated input: %d tokens · Ctrl+C to cancel", "入力推定 %d トークン · Ctrl+C で中断"), chat.EstimateInput(req)))
	}
	var streamed, answerShown bool
	var answer, earlierAnswer strings.Builder
	started := time.Now()
	preview := replyPreview{out: a.out, size: a.replySize, render: a.formatReplyPreview, color: a.color, immediate: a.replySize != nil}
	var uiMu, spinnerMu sync.Mutex
	busyBrowsing := false
	stopSpinner := func() {}
	setSpinner := func(next func()) {
		spinnerMu.Lock()
		previous := stopSpinner
		stopSpinner = next
		previous()
		spinnerMu.Unlock()
	}
	stopCurrentSpinner := func() { setSpinner(func() {}) }
	if a.markdown != nil {
		setSpinner(preview.showSpinner(a.tr("正在生成回答…", "Generating response…", "回答を生成中…")))
	}
	var watchStop chan struct{}
	var watchDone chan struct{}
	var watchErr chan error
	var watchPause chan bool
	if a.interactive && a.editor != nil && a.editor.BrowserPolicy != nil {
		watchStop, watchDone, watchErr, watchPause = make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan bool)
		a.busyBrowserPause = func(paused bool) {
			select {
			case watchPause <- paused:
			case <-watchDone:
			}
		}
		defer func() { a.busyBrowserPause = nil }()
		go func() {
			defer close(watchDone)
			err := a.editor.WatchBusyBrowser(ctx, watchStop, watchPause, func() {
				uiMu.Lock()
				busyBrowsing = true
				uiMu.Unlock()
				stopCurrentSpinner()
				uiMu.Lock()
				preview.reset()
				uiMu.Unlock()
			}, func() {
				uiMu.Lock()
				preview.reset()
				preview.feed(answer.String())
				busyBrowsing = false
				uiMu.Unlock()
			}, cancel)
			watchErr <- err
		}()
	}
	turnToolCalls := 0
	if len(req.Tools) > 0 {
		req.OnToolCall = func(call chat.ToolCall) {
			uiMu.Lock()
			defer uiMu.Unlock()
			if !busyBrowsing {
				stopCurrentSpinner()
			}
			if text := strings.TrimSpace(answer.String()); text != "" {
				if earlierAnswer.Len() > 0 {
					earlierAnswer.WriteString("\n\n")
				}
				earlierAnswer.WriteString(text)
			}
			answer.Reset()
			if !busyBrowsing {
				preview.reset()
			}
			streamed = false
			if a.markdown != nil && !busyBrowsing {
				label := formatToolCallSummary(call) + "…"
				xerj := false
				switch call.Name {
				case semanticSearchTool.Name:
					xerj = true
					if a.needsWorkspaceIndex() {
						label = a.tr("XERJ · 正在创建项目索引…", "XERJ · creating the project index…", "XERJ · プロジェクト索引を作成中…")
					} else {
						label = a.tr("XERJ · 正在检索项目…", "XERJ · searching the project…", "XERJ · プロジェクトを検索中…")
					}
				}
				if xerj {
					setSpinner(preview.showXerjSpinner(label))
				} else {
					setSpinner(preview.showSpinner(label))
				}
			}
		}
		req.OnToolResult = func(call chat.ToolCall, elapsed time.Duration, out chat.ToolOutput, err error) {
			turnToolCalls++
			uiMu.Lock()
			defer uiMu.Unlock()
			if busyBrowsing {
				return
			}
			stopCurrentSpinner()
			preview.reset()
			if a.printErrors == nil {
				fmt.Fprintln(a.out, formatToolResultStyled(call, elapsed, out, err, a.color))
				if err == nil && (call.Name == "write" || call.Name == "edit") {
					if _, diff, ok := strings.Cut(out.Text, "\n"); ok {
						fmt.Fprintln(a.out, styleFileDiff(strings.TrimSuffix(diff, "\n"), a.color))
					}
				}
			}
			if a.markdown != nil {
				setSpinner(preview.showSpinner(a.tr("继续分析中…", "Continuing…", "分析を続けています…")))
			}
		}
	}
	var notificationPaint time.Time
	result := a.backend.Send(ctx, req, func(s string) {
		uiMu.Lock()
		defer uiMu.Unlock()
		answer.WriteString(s)
		if busyBrowsing {
			return
		}
		if a.interactive && a.editor != nil && time.Since(notificationPaint) >= 150*time.Millisecond {
			a.editor.PaintTop()
			notificationPaint = time.Now()
		}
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
			answerShown = answerShown || preview.rows > 0
		} else {
			streamed = true
			visible := clean(s)
			answerShown = answerShown || strings.TrimSpace(visible) != ""
			fmt.Fprint(a.out, visible)
		}
	})
	if watchStop != nil {
		close(watchStop)
		<-watchDone
		if err := <-watchErr; err != nil {
			a.problem(err)
		}
	}
	stopCurrentSpinner()
	canceled := ctx.Err() != nil
	cancel()
	uiMu.Lock()
	preview.clear()
	uiMu.Unlock()
	interrupted := canceled || result.StopReason == "interrupted"
	if interrupted && answerShown {
		if result.Text == "" {
			result.Text = answer.String()
		}
		if earlierAnswer.Len() > 0 {
			if strings.TrimSpace(result.Text) != "" {
				earlierAnswer.WriteString("\n\n" + result.Text)
			}
			result.Text = earlierAnswer.String()
		}
	}
	if a.markdown != nil && result.Text != "" {
		a.renderReply(result.Text)
	} else if streamed || (interrupted && answerShown) {
		fmt.Fprintln(a.out)
	} else if result.Text != "" {
		a.renderReply(result.Text)
	}
	status := "complete"
	if interrupted {
		status = "interrupted"
	} else if result.Err != nil {
		status = "error"
	}
	if status != "complete" {
		a.requestFailed = true
	}
	a.problem(result.Err)
	if a.printErrors == nil && result.Err == nil && result.StopReason == "max_tokens" {
		a.line(a.tr("模型服务报告输出被截断，请继续提问以接续回答。", "The model service truncated the response. Ask to continue.", "モデルサービスが回答を打ち切りました。続きを依頼してください。"))
	}
	t := store.Turn{Model: a.effectiveModel(), User: msg, Assistant: result.Text, Usage: result.Usage, Status: status, Timestamp: time.Now().UTC().Format(time.RFC3339Nano), ToolRounds: storeToolRounds(result.ToolTurns)}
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
	} else if status == "interrupted" && answerShown {
		a.draft = nil
	} else {
		a.draft = parts
	}
	if a.printErrors != nil {
		return true
	}
	elapsed := time.Since(started)
	if a.replySize == nil {
		a.tokens(t.Usage, t.Model, elapsed)
	} else {
		parts := []string{fmt.Sprintf("%.1fs", elapsed.Seconds())}
		if u := t.Usage; u != nil {
			parts = append(parts, fmt.Sprintf("↑%s ↓%s", terminal.FormatTokens(u.InputTokens), terminal.FormatTokens(u.OutputTokens)))
			if u.CacheReadTokens > 0 || u.CacheWriteTokens > 0 {
				denom := u.UncachedInput() + max(0, u.CacheReadTokens) + max(0, u.CacheWriteTokens)
				if denom > 0 {
					hit := float64(max(0, u.CacheReadTokens)) / float64(denom) * 100
					parts = append(parts, fmt.Sprintf("CH%.0f%%", hit))
				}
			}
			if turnToolCalls == 1 {
				parts = append(parts, "1 tool")
			} else if turnToolCalls > 1 {
				parts = append(parts, fmt.Sprintf("%d tools", turnToolCalls))
			}
			if elapsed > 0 {
				parts = append(parts, fmt.Sprintf("%.1f tok/s", float64(u.OutputTokens)/elapsed.Seconds()))
			}
			if t.EstimatedCost != nil {
				parts = append(parts, fmt.Sprintf("≈$%.4f", *t.EstimatedCost))
			}
		} else if turnToolCalls > 0 {
			if turnToolCalls == 1 {
				parts = append(parts, "1 tool")
			} else {
				parts = append(parts, fmt.Sprintf("%d tools", turnToolCalls))
			}
		}
		a.line("  " + strings.Join(parts, " · "))
		fmt.Fprintln(a.out)
	}
	return true
}

const maxSavedToolText = 64 << 10

func storeToolRounds(turns []chat.ToolTurn) []store.ToolRound {
	if len(turns) == 0 {
		return nil
	}
	out := make([]store.ToolRound, 0, len(turns))
	for _, turn := range turns {
		round := store.ToolRound{Text: limitSavedToolText(turn.Text), Calls: make([]store.ToolCallTrace, 0, len(turn.Calls))}
		for _, call := range turn.Calls {
			round.Calls = append(round.Calls, store.ToolCallTrace{ID: call.ID, Name: call.Name, Arguments: limitSavedToolText(call.Arguments), Result: limitSavedToolText(turn.Results[call.ID])})
		}
		out = append(out, round)
	}
	return out
}

func limitSavedToolText(text string) string {
	if len(text) <= maxSavedToolText {
		return text
	}
	const suffix = " [tool trace truncated]"
	limit := maxSavedToolText - len(suffix)
	for limit > 0 && !utf8.ValidString(text[:limit]) {
		limit--
	}
	return text[:limit] + suffix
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
	a.showUsage()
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
func (a *app) browsePiSession(session store.Session) {
	if a.editor == nil {
		return
	}
	previous := a.session
	a.session = session
	defer func() { a.session = previous }()
	a.problem(a.editor.BrowseTranscript(a.browseTranscript))
}

func currentProjectPiSessions(query string) []store.Session {
	cwd, err := os.Getwd()
	if err != nil {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var sessions []store.Session
	for _, session := range listPiSessions(piProjectRoot(home, cwd)) {
		if piSessionMatches(session, query) {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func piSessionMatches(s store.Session, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || strings.Contains(strings.ToLower(s.Name+" "+s.ID+" "+s.Model), query) {
		return true
	}
	for _, turn := range s.Turns {
		if strings.Contains(strings.ToLower(turn.User+" "+turn.Assistant), query) {
			return true
		}
	}
	return false
}

func (a *app) chooseSession(title, query string) (store.Session, bool) {
	if a.editor == nil {
		return store.Session{}, false
	}
	sessions, err := a.history.ListTranscripts(query)
	if err != nil {
		a.problem(err)
		return store.Session{}, false
	}
	// Terminal resume always includes read-only Pi sessions for the current
	// working directory. The WebPiSessions preference controls only web UI.
	sessions = append(sessions, currentProjectPiSessions(query)...)
	if len(sessions) == 0 {
		a.line(a.tr("没有匹配会话。", "No matching sessions.", "該当する会話はありません。"))
		return store.Session{}, false
	}
	options := make([]terminal.Choice, 0, len(sessions))
	for _, s := range sessions {
		marker := ""
		if s.ID == a.session.ID {
			marker = " ●"
		}
		var search strings.Builder
		search.WriteString(s.ID)
		preview := s.Name + marker + " · " + s.Model
		for _, turn := range s.Turns {
			search.WriteByte(' ')
			search.WriteString(turn.User)
			search.WriteByte(' ')
			search.WriteString(turn.Assistant)
		}
		if len(s.Turns) > 0 {
			last := s.Turns[len(s.Turns)-1]
			preview += " · " + strings.Join(strings.Fields(historyPrompt(last.User)), " ")
		}
		options = append(options, terminal.Choice{Label: preview, Search: search.String(), Sort: s.Name + " " + s.ID})
	}
	initial := slices.IndexFunc(sessions, func(s store.Session) bool { return s.ID == a.session.ID })
	idx, err := a.editor.SelectSessions(title, options, initial)
	if err != nil || idx < 0 || idx >= len(sessions) {
		return store.Session{}, false
	}
	if strings.HasPrefix(sessions[idx].ID, "pi-") {
		a.browsePiSession(sessions[idx])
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
	if command == "/thinking" {
		command = "/think"
	}
	if a.editor != nil {
		var ok bool
		args, ok = a.commandOptions(command, args)
		if !ok {
			return true
		}
	}
	switch command {
	case "/exit", "/quit", "/q":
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
		a.openSession(s)
	case "/session":
		if len(args) != 0 {
			bad()
			break
		}
		a.sessionInfo()
	case "/settings":
		if len(args) != 0 {
			bad()
			break
		}
		if a.editor != nil {
			a.settingsMenu()
		} else {
			a.command("/config")
		}
	case "/name":
		if len(args) == 0 {
			a.line(a.session.Name)
			break
		}
		next := a.session
		next.Name = strings.Join(args, " ")
		if err := a.history.State(&next); err != nil {
			a.problem(err)
			break
		}
		a.session = next
		a.line(next.Name)
	case "/resume", "/switch":
		var s store.Session
		var ok bool
		if len(args) == 0 {
			s, ok = a.chooseSession(a.tr("恢复会话", "Resume Session", "会話を再開"), "")
		} else if len(args) == 1 {
			if strings.HasPrefix(args[0], "pi-") {
				for _, session := range currentProjectPiSessions("") {
					if session.ID == args[0] {
						s, ok = session, true
						break
					}
				}
				if !ok {
					a.problem(errors.New("Pi session not found in the current project"))
				}
			} else {
				s, e = a.history.Load(args[0])
				ok = e == nil
				if e != nil {
					a.problem(e)
				}
			}
		} else {
			bad()
			break
		}
		if !ok {
			break
		}
		if strings.HasPrefix(s.ID, "pi-") {
			a.browsePiSession(s)
		} else {
			a.openSession(s)
		}
	case "/history", "/search":
		sessions, e := a.history.List(strings.Join(args, " "))
		if e != nil {
			a.problem(e)
			break
		}
		if len(sessions) == 0 {
			a.line(a.tr("没有匹配会话。", "No matching sessions.", "該当する会話はありません。"))
			break
		}
		rows := make([]infoRow, 0, len(sessions))
		for _, session := range sessions {
			rows = append(rows, infoRow{session.ID[:min(len(session.ID), 12)], session.Name})
		}
		a.info(a.tr("会话历史", "Session history", "会話履歴"), rows...)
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
	case "/compact":
		if len(args) != 0 {
			bad()
			break
		}
		a.compactContext()
	case "/clear":
		if len(args) != 0 {
			bad()
			break
		}
		fmt.Fprint(a.out, "\x1b[2J\x1b[H")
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
		a.showTurns(start)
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
		path, err := a.exportSession(args)
		if err != nil {
			a.problem(err)
		} else {
			a.info(a.tr("会话已导出", "Session exported", "会話を書き出しました"), infoRow{a.tr("文件", "File", "ファイル"), path})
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
	case "/harness":
		if len(args) == 1 && store.ValidHarness(args[0]) {
			mode := args[0]
			if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
				p.Harness = mode
				return nil
			}); err != nil {
				a.problem(err)
				break
			}
			a.cfg.Harness = mode
		} else if len(args) != 0 {
			a.line("Usage: /harness [chat|readonly|full]")
			break
		}
		a.showHarness()
	case "/style":
		mode := strings.ToLower(strings.Join(args, " "))
		if mode == "chat only" {
			mode = store.StyleChatOnly
		}
		if store.ValidStyle(mode) {
			a.cfg.Style = mode
			if mode == store.StyleChatOnly {
				a.cfg.Thinking = chat.ThinkingOff
			}
			a.problem(a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
				p.Style = mode
				return nil
			}))
		} else if len(args) != 0 {
			a.line(a.tr("用法：/style [brief|normal|detailed|chat-only]", "Usage: /style [brief|normal|detailed|chat-only]", "使い方：/style [brief|normal|detailed|chat-only]"))
			break
		}
		a.showStyle()
	case "/index":
		if len(args) == 0 || len(args) == 1 && args[0] == "status" {
			a.showIndex()
			break
		}
		if len(args) != 1 {
			a.line(a.tr("用法：/index [enable|disable|status|build|clear]", "Usage: /index [enable|disable|status|build|clear]", "使い方：/index [enable|disable|status|build|clear]"))
			break
		}
		switch args[0] {
		case "enable", "disable":
			a.setIndexEnabled(args[0] == "enable")
		case "build", "refresh":
			interrupt, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			ctx, cancel := context.WithTimeout(interrupt, 10*time.Minute)
			err := a.buildIndex(ctx)
			cancel()
			interrupted := interrupt.Err() != nil
			stop()
			if interrupted && err != nil {
				a.line(a.tr("已取消索引构建。", "Index build cancelled.", "インデックスの構築をキャンセルしました。"))
			} else {
				a.problem(err)
			}
		case "clear":
			if err := a.clearSemanticIndex(); err != nil {
				a.problem(err)
				break
			}
			a.line(a.tr("语义索引已清除。", "Semantic index cleared.", "セマンティックインデックスを削除しました。"))
		default:
			bad()
		}
	case "/xerj":
		if !pluginIsInstalled("xerj") {
			a.problem(errors.New("install the XERJ plugin first with /plugins"))
			break
		}
		if len(args) != 0 || a.editor == nil || !a.interactive {
			bad()
			break
		}
		a.xerjSettings()
	case "/plugins":
		if len(args) != 0 {
			bad()
			break
		}
		a.pluginSettings()
	case "/update":
		if len(args) != 0 {
			a.line(a.tr("用法：/update", "Usage: /update", "使い方：/update"))
			break
		}
		a.runUpdate()
	case "/web":
		if len(args) == 0 {
			a.line(fmt.Sprintf("Web service: %s · %s", a.onOff(a.cfg.WebEnabled), webServiceDetails(a.cfg.WebAddr)))
			break
		}
		if len(args) != 1 || args[0] != "on" && args[0] != "off" {
			a.line("Usage: /web [on|off]")
			break
		}
		enabled := args[0] == "on"
		if enabled {
			if _, err := pluginManager().PackagePath("web-chat"); err != nil {
				a.problem(errors.New("Install and enable Web Chat through /plugins first"))
				break
			}
		}
		if err := a.refreshPluginState("web-chat", enabled); err != nil {
			a.problem(err)
			break
		}
		a.line(fmt.Sprintf("Web service: %s · %s", a.onOff(enabled), webServiceDetails(a.cfg.WebAddr)))
	case "/config":
		if len(args) != 0 {
			bad()
			break
		}
		a.showConfig()
		a.showHarness()
	case "/":
		if len(args) != 0 {
			bad()
			break
		}
		a.showHelp()
	case "/help":
		if len(args) != 0 {
			bad()
			break
		}
		a.showHelp()
	default:
		if suggestions := a.suggestCommands(command); len(suggestions) > 0 {
			a.line(fmt.Sprintf(
				a.tr("未知命令 %s · 相近命令：%s · 输入 / 打开菜单", "Unknown command %s · Did you mean: %s · Type / for menu", "不明なコマンド %s · 候補：%s · / でメニュー"),
				command, strings.Join(suggestions, ", "),
			))
		} else {
			bad()
		}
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
			img, e = images.Read(path, a.imageMaxEdge(), a.imageMaxBytes())
		}
	case len(args) == 2 && args[0] == "file":
		img, e = images.Read(expandPath(args[1]), a.imageMaxEdge(), a.imageMaxBytes())
	case len(args) == 1:
		img, e = images.Read(expandPath(args[0]), a.imageMaxEdge(), a.imageMaxBytes())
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

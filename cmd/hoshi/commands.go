package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

type slashCommand struct {
	name string
	desc string
	subs []string
}

func (a *app) slashCommands() []slashCommand {
	toolsState := a.tr("关闭", "off", "無効")
	if a.cfg.Tools {
		toolsState = a.tr("开启", "on", "有効")
	}
	thinkState := string(a.cfg.Thinking)
	if thinkState == "" {
		thinkState = "auto"
	}
	ecoState := a.tr("关闭", "off", "無効")
	if a.cfg.Eco {
		ecoState = a.tr("开启", "on", "有効")
	}
	styleState := a.styleLabel(a.cfg.Style)
	indexState := a.tr("关闭", "off", "無効")
	if a.cfg.Index.Enabled {
		indexState = a.tr("开启", "on", "有効")
	}
	if a.cfg.Eco {
		indexState += " · eco"
	}
	return []slashCommand{
		{"/model", a.tr("选择或下载模型", "Select or download a model", "モデルを選択・ダウンロード"), nil},
		{"/eco", a.tr("省 Token 模式", "Token-saver mode", "トークン節約モード") + " [" + ecoState + "]", []string{"on", "off"}},
		{"/style", a.tr("回答详略风格", "Response length style", "回答の詳しさ") + " [" + styleState + "]", []string{"brief", "normal", "detailed"}},
		{"/index", a.tr("语义索引（RAG）", "Semantic index (RAG)", "セマンティックインデックス") + " [" + indexState + "]", []string{"status", "build", "clear"}},
		{"/update", a.tr("检查并安装最新版本", "Check for and install the latest release", "最新版を確認・インストール"), nil},
		{"/tools", a.tr("只读文件工具", "Read-only workspace tools", "読み取り専用ツール") + " [" + toolsState + "]", []string{"on", "off"}},
		{"/think", a.tr("切换推理模式", "Change thinking mode", "思考モードを変更") + " [" + thinkState + "]", []string{"off", "on", "auto"}},
		{"/compact", a.tr("压缩上下文摘要", "Compact history into a summary", "文脈を要約圧縮"), nil},
		{"/clear", a.tr("清空模型上下文", "Clear model context", "モデルの文脈を消去"), nil},
		{"/session", a.tr("切换会话", "Switch or resume a session", "会話を切り替え"), nil},
		{"/new", a.tr("新建会话", "Start a new session", "新しい会話を開始"), nil},
		{"/history", a.tr("搜索会话", "Search sessions", "会話を検索"), nil},
		{"/show", a.tr("查看对话内容", "Show conversation", "会話の内容を表示"), nil},
		{"/tokens", a.tr("查看 Token 用量", "Show token usage", "トークン使用量を表示"), nil},
		{"/config", a.tr("查看当前配置", "Show configuration", "現在の設定を表示"), nil},
		{"/image", a.tr("管理图片", "Manage images", "画像を管理"), []string{"paste", "list", "drop", "reuse"}},
		{"/editor", a.tr("外部编辑器编写长消息", "Edit a long message externally", "外部エディターで編集"), nil},
		{"/rename", a.tr("重命名会话", "Rename a session", "会話の名前を変更"), nil},
		{"/delete", a.tr("删除会话", "Delete a session", "会話を削除"), nil},
		{"/export", a.tr("导出会话", "Export a session", "会話を書き出す"), nil},
		{"/lang", a.tr("切换语言", "Change language", "言語を変更") + " [" + a.lang + "]", []string{"zh", "en", "ja"}},
		{"/help", a.tr("查看命令与快捷键", "Show commands and shortcuts", "コマンドと操作を表示"), nil},
		{"/exit", a.tr("退出（别名 /quit /q）", "Exit (aliases /quit /q)", "終了（別名 /quit /q）"), nil},
	}
}

func (a *app) commandMenu() bool {
	cmds := a.slashCommands()
	labels := make([]string, len(cmds))
	for i, c := range cmds {
		labels[i] = fmt.Sprintf("%-9s  %s", c.name, c.desc)
	}
	idx, err := a.editor.Select(a.tr("命令（↑↓ 选择 · 输入筛选 · Esc 取消）", "Commands (↑↓ move · type to filter · Esc cancel)", "コマンド（↑↓ 選択 · 入力で絞込 · Esc 取消）"), labels)
	if err != nil || idx < 0 || idx >= len(cmds) {
		return true
	}
	return a.command(cmds[idx].name)
}

func (a *app) showHelp() {
	cmds := a.slashCommands()
	var b strings.Builder
	for _, c := range cmds {
		if a.color {
			fmt.Fprintf(&b, "  \x1b[36m%-9s\x1b[0m  \x1b[90m%s\x1b[39m\n", c.name, c.desc)
		} else {
			fmt.Fprintf(&b, "  %-9s  %s\n", c.name, c.desc)
		}
	}
	fmt.Fprint(a.out, b.String())
	a.line("  " + a.tr("Enter 发送 · Esc+Enter 换行 · Tab 补全 · Ctrl+O 工具 · Ctrl+T 推理 · Ctrl+G 粘贴图片 · Ctrl+R 查历史 · Ctrl+C×2/Ctrl+D 退出",
		"Enter send · Esc+Enter newline · Tab complete · Ctrl+O tools · Ctrl+T thinking · Ctrl+G paste image · Ctrl+R history · Ctrl+C×2/Ctrl+D exit",
		"Enter 送信 · Esc+Enter 改行 · Tab 補完 · Ctrl+O ツール · Ctrl+T 思考 · Ctrl+G 画像貼付 · Ctrl+R 履歴 · Ctrl+C×2/Ctrl+D 終了"))
}

func (a *app) suggestCommands(unknown string) []string {
	lower := strings.ToLower(strings.TrimSpace(unknown))
	if !strings.HasPrefix(lower, "/") {
		return nil
	}
	needle := strings.TrimPrefix(lower, "/")
	if needle == "" {
		return nil
	}
	var out []string
	for _, c := range a.slashCommands() {
		name := strings.TrimPrefix(c.name, "/")
		if strings.HasPrefix(name, needle) || strings.Contains(name, needle) {
			out = append(out, c.name)
			if len(out) == 3 {
				break
			}
		}
	}
	return out
}

func (a *app) completeCommand(current string) (string, []string) {
	trimmed := strings.TrimLeft(current, " ")
	if !strings.HasPrefix(trimmed, "/") {
		return "", nil
	}
	cmds := a.slashCommands()
	if space := strings.IndexByte(trimmed, ' '); space >= 0 {
		cmdName := strings.ToLower(trimmed[:space])
		subPrefix := strings.ToLower(strings.TrimLeft(trimmed[space+1:], " "))
		for _, c := range cmds {
			if c.name == cmdName && len(c.subs) > 0 {
				var matches []string
				for _, sub := range c.subs {
					if strings.HasPrefix(sub, subPrefix) {
						matches = append(matches, c.name+" "+sub)
					}
				}
				if len(matches) == 1 {
					return matches[0], nil
				}
				if len(matches) > 1 {
					return "", matches
				}
				return "", nil
			}
		}
		return "", nil
	}
	lower := strings.ToLower(trimmed)
	var names []string
	var labels []string
	for _, c := range cmds {
		if strings.HasPrefix(c.name, lower) {
			names = append(names, c.name)
			labels = append(labels, fmt.Sprintf("%-9s  %s", c.name, c.desc))
		}
	}
	if len(names) == 1 {
		for _, c := range cmds {
			if c.name == names[0] && len(c.subs) > 0 {
				return names[0] + " ", nil
			}
		}
		return names[0], nil
	}
	if len(names) > 1 {
		lcp := commonPrefix(names)
		if len(lcp) > len(trimmed) {
			return lcp, nil
		}
		return "", labels
	}
	return "", nil
}

func commonPrefix(items []string) string {
	if len(items) == 0 {
		return ""
	}
	prefix := items[0]
	for _, s := range items[1:] {
		for !strings.HasPrefix(s, prefix) {
			if prefix == "" {
				return ""
			}
			prefix = prefix[:len(prefix)-1]
		}
	}
	return prefix
}

func (a *app) promptText(label string) (string, bool) {
	a.line(label + " · " + a.tr("Ctrl+C 取消", "Ctrl+C cancels", "Ctrl+C で取消"))
	parts, err := a.editor.Read(nil, nil, nil)
	if err != nil {
		if !errors.Is(err, terminal.ErrInterrupted) && !errors.Is(err, io.EOF) {
			a.problem(err)
		}
		return "", false
	}
	var text strings.Builder
	for _, part := range parts {
		if part.Paste != nil {
			text.WriteString(*part.Paste)
		} else {
			text.WriteString(part.Text)
		}
	}
	value := strings.TrimSpace(text.String())
	if strings.ContainsAny(value, "\r\n") {
		a.line(a.tr("请输入单行文字。", "Enter a single line.", "1 行で入力してください。"))
		return "", false
	}
	return value, true
}

func (a *app) openSession(s store.Session) {
	a.session = s
	a.draft = nil
	a.line(s.ID + " · " + s.Name)
	a.showModel()
}

func (a *app) confirm(label, action string) bool {
	idx, err := a.editor.Select(label, []string{a.tr("取消", "Cancel", "キャンセル"), action})
	return err == nil && idx == 1
}

// commandOptions fills in arguments from menus and prompts before the existing command runs.
func (a *app) commandOptions(command string, args []string) ([]string, bool) {
	if len(args) != 0 {
		if command == "/rename" && len(args) == 1 {
			name, ok := a.promptText(a.tr("输入新会话名称", "Enter a new session name", "新しい会話名を入力"))
			return append(args, name), ok && name != ""
		}
		return args, true
	}
	switch command {
	case "/lang":
		languages := []string{"zh", "en", "ja"}
		idx, err := a.editor.Select(a.tr("选择界面语言", "Choose interface language", "表示言語を選択")+" · "+a.lang,
			[]string{"zh · 简体中文", "en · English", "ja · 日本語"}, slices.Index(languages, a.lang))
		if err != nil {
			return nil, false
		}
		return []string{languages[idx]}, true
	case "/think":
		modes := []string{"off", "on", "auto"}
		idx, err := a.editor.Select(a.tr("选择推理模式", "Choose thinking mode", "思考モードを選択")+" · "+string(a.cfg.Thinking), []string{
			"off · " + a.tr("关闭", "Off", "無効"),
			"on · " + a.tr("开启", "On", "有効"),
			"auto · " + a.tr("模型默认", "Model default", "モデル既定"),
		}, slices.Index(modes, string(a.cfg.Thinking)))
		if err != nil {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/tools":
		modes := []string{"on", "off"}
		current := "off"
		if a.cfg.Tools {
			current = "on"
		}
		idx, err := a.editor.Select(a.tr("只读文件工具", "Read-only workspace tools", "読み取り専用ツール")+" · "+current, []string{
			"on · " + a.tr("开启（ls / find / grep / read）", "On (ls / find / grep / read)", "有効（ls / find / grep / read）"),
			"off · " + a.tr("关闭（纯聊天，最省 Token）", "Off (chat only, fewest tokens)", "無効（チャットのみ、トークン最小）"),
		}, slices.Index(modes, current))
		if err != nil {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/eco":
		modes := []string{"on", "off"}
		current := "off"
		if a.cfg.Eco {
			current = "on"
		}
		idx, err := a.editor.Select(a.tr("省 Token 模式", "Token-saver mode", "トークン節約モード")+" · "+current, []string{
			"on · " + a.tr("开启（缩历史/工具/图片与输出预算）", "On (tighter history, tools, images & output)", "有効（履歴・ツール・画像・出力を節約）"),
			"off · " + a.tr("关闭（标准预算）", "Off (standard budgets)", "無効（標準予算）"),
		}, slices.Index(modes, current))
		if err != nil {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/style":
		modes := []string{"brief", "normal", "detailed"}
		current := a.cfg.Style
		if current == "" {
			current = "normal"
		}
		idx, err := a.editor.Select(a.tr("回答详略风格", "Response style", "回答の詳しさ")+" · "+a.styleLabel(current), []string{
			"brief · " + a.tr("简洁（直给结论、零废话）", "Brief (direct answer, no filler)", "簡潔（結論優先、無駄なし）"),
			"normal · " + a.tr("标准（模型默认，0 额外 Token）", "Normal (model default, 0 extra tokens)", "標準（モデル既定、追加トークンなし）"),
			"detailed · " + a.tr("详细（展开原理、边界与示例）", "Detailed (reasoning, edge cases & examples)", "詳細（理由・境界条件・具体例を展開）"),
		}, slices.Index(modes, current))
		if err != nil {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/new":
		name, ok := a.promptText(a.tr("会话名称（留空使用默认名称）", "Session name (blank uses the default)", "会話名（空欄で既定名）"))
		return []string{name}, ok
	case "/history", "/search":
		query, ok := a.promptText(a.tr("搜索会话（留空显示全部）", "Search sessions (blank shows all)", "会話を検索（空欄で全件）"))
		if ok {
			if s, found := a.chooseSession(a.tr("选择会话以继续", "Choose a session to resume", "再開する会話を選択"), query); found {
				a.openSession(s)
			}
		}
		return nil, false
	case "/rename":
		s, ok := a.chooseSession(a.tr("选择要重命名的会话", "Choose a session to rename", "名前を変更する会話を選択"), "")
		if !ok {
			return nil, false
		}
		name, ok := a.promptText(a.tr("输入新会话名称", "Enter a new session name", "新しい会話名を入力"))
		return []string{s.ID, name}, ok && name != ""
	case "/show":
		turns := len(a.session.Turns)
		if turns == 0 {
			a.line(a.tr("当前会话没有对话记录。", "This session has no turns.", "この会話に履歴はありません。"))
			return nil, false
		}
		if turns <= 5 {
			return nil, true
		}
		idx, err := a.editor.Select(a.tr("选择显示范围", "Choose which turns to show", "表示する範囲を選択"), []string{
			a.tr("最近 5 轮", "Last 5 turns", "直近 5 ターン"),
			a.tr("全部", "All turns", "すべて"),
		})
		if err != nil {
			return nil, false
		}
		return []string{strconv.Itoa([]int{5, turns}[idx])}, true
	case "/export":
		path, ok := a.promptText(a.tr("导出路径（留空使用默认文件名）", "Export path (blank uses the default filename)", "出力先（空欄で既定ファイル名）"))
		if path == "" {
			return nil, ok
		}
		return []string{path}, ok
	case "/clear":
		return nil, a.confirm(a.tr("清空发送给模型的上下文？", "Clear the context sent to the model?", "モデルに送る文脈を消去しますか？"),
			a.tr("清空上下文", "Clear context", "文脈を消去"))
	case "/exit", "/quit", "/q":
		return nil, true
	case "/image":
		return a.imageOptions()
	case "/editor":
		return args, true
	}
	return args, true
}

func (a *app) imageOptions() ([]string, bool) {
	idx, err := a.editor.Select(a.tr("管理图片", "Manage images", "画像を管理"), []string{
		a.tr("添加图片文件", "Attach an image file", "画像ファイルを添付"),
		a.tr("粘贴剪贴板图片", "Paste an image from the clipboard", "クリップボードの画像を貼り付け"),
		a.tr("查看待发送图片", "List pending images", "添付画像を一覧表示"),
		a.tr("移除待发送图片", "Remove a pending image", "添付画像を外す"),
		a.tr("复用历史图片", "Reuse a saved image", "履歴の画像を再利用"),
	})
	if err != nil {
		return nil, false
	}
	switch idx {
	case 0:
		path, ok := a.promptText(a.tr("输入图片文件路径", "Enter the image file path", "画像ファイルのパスを入力"))
		return []string{"file", path}, ok && path != ""
	case 1:
		return []string{"paste"}, true
	case 2:
		return []string{"list"}, true
	case 3:
		return a.chooseImageToDrop()
	default:
		return a.chooseImageToReuse()
	}
}

func (a *app) chooseImageToDrop() ([]string, bool) {
	var options []string
	var numbers []string
	for i, part := range a.draft {
		if part.Image != nil {
			options = append(options, fmt.Sprintf("#%d · %s", i+1, part.Image.Name))
			numbers = append(numbers, strconv.Itoa(i+1))
		}
	}
	if len(options) == 0 {
		return []string{"list"}, true
	}
	options = append(options, a.tr("移除所有图片", "Remove all images", "すべての添付画像を外す"))
	numbers = append(numbers, "all")
	idx, err := a.editor.Select(a.tr("选择要移除的图片", "Choose an image to remove", "外す画像を選択"), options)
	if err != nil {
		return nil, false
	}
	return []string{"drop", numbers[idx]}, true
}

func (a *app) chooseImageToReuse() ([]string, bool) {
	var options []string
	var ids [][2]string
	for i, turn := range a.session.Turns {
		for j, image := range turn.Attachments {
			if image.File != "" {
				options = append(options, fmt.Sprintf("#%d/%d · %s", i+1, j+1, image.Name))
				ids = append(ids, [2]string{strconv.Itoa(i + 1), strconv.Itoa(j + 1)})
			}
		}
	}
	if len(options) == 0 {
		a.line(a.tr("当前会话没有已保存的图片。", "This session has no saved images.", "この会話に保存された画像はありません。"))
		return nil, false
	}
	idx, err := a.editor.Select(a.tr("选择要复用的图片", "Choose a saved image to reuse", "再利用する画像を選択"), options)
	if err != nil {
		return nil, false
	}
	return []string{"reuse", ids[idx][0], ids[idx][1]}, true
}

func (a *app) editMessage(initial string) {
	command := os.Getenv("VISUAL")
	if strings.TrimSpace(command) == "" {
		command = os.Getenv("EDITOR")
	}
	if strings.TrimSpace(command) == "" {
		a.problem(errors.New("set VISUAL or EDITOR to use /editor"))
		return
	}
	args, err := splitWords(command)
	if err != nil || len(args) == 0 {
		a.problem(errors.New("invalid VISUAL or EDITOR command"))
		return
	}
	file, err := os.CreateTemp("", "hoshi-message-*.txt")
	if err != nil {
		a.problem(err)
		return
	}
	path := file.Name()
	defer os.Remove(path)
	if err = file.Chmod(0600); err == nil {
		_, err = file.WriteString(initial)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		a.problem(err)
		return
	}
	cmd := exec.Command(args[0], append(args[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err = cmd.Run(); err != nil {
		a.problem(err)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		a.problem(err)
		return
	}
	if len(data) > 16<<20 {
		a.problem(errors.New("edited message exceeds 16 MiB"))
		return
	}
	text := string(data)
	if strings.TrimSpace(text) == "" {
		a.line(a.tr("编辑内容为空。", "Edited message is empty.", "編集内容が空です。"))
		return
	}
	a.draft = []terminal.Part{{Paste: &text}}
	a.line(a.tr("长消息已放入输入框，按 Enter 发送。", "Message loaded into the draft. Press Enter to send.", "入力欄に読み込みました。Enter で送信します。"))
}

func (a *app) compactContext() {
	var history []chat.Pair
	start := min(max(a.session.ContextStart, 0), len(a.session.Turns))
	for _, t := range a.session.Turns[start:] {
		if t.Status == "complete" && strings.TrimSpace(t.User) != "" && strings.TrimSpace(t.Assistant) != "" {
			history = append(history, chat.Pair{User: t.User, Assistant: t.Assistant})
		}
	}
	if len(history) < 2 {
		a.line(a.tr("当前上下文较短，无需压缩。", "Current context is already short; nothing to compact.", "現在の文脈は短いため圧縮は不要です。"))
		return
	}
	if a.session.Model == "" {
		a.problem(errors.New(a.tr("请先用 /model <ID> 设置模型。", "Choose a model with /model <ID>.", "/model <ID> でモデルを選んでください。")))
		return
	}
	compactPrompt := "Summarize our conversation so far into concise bullet points. Preserve key facts, file paths, decisions, and open questions. Output only the summary."
	maxOut := min(a.cfg.MaxOutput, 1024)
	if maxOut < 1 {
		maxOut = 1024
	}
	req, _, _, err := chat.Trim(chat.Request{
		Model:     a.session.Model,
		Text:      compactPrompt,
		History:   history,
		MaxOutput: maxOut,
		Thinking:  a.cfg.Thinking,
	}, a.cfg.MaxInput)
	if err != nil {
		a.problem(err)
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	preview := replyPreview{out: a.out, size: a.replySize, color: a.color, immediate: a.replySize != nil}
	stopSpinner := func() {}
	if a.markdown != nil {
		stopSpinner = preview.showSpinner(a.tr("正在压缩上下文…", "Compacting context…", "文脈を圧縮中…"))
	}
	result := a.backend.Send(ctx, req, nil)
	stopSpinner()
	if result.Err != nil {
		a.problem(result.Err)
		return
	}
	summary := strings.TrimSpace(result.Text)
	if summary == "" {
		a.problem(errors.New("empty summary"))
		return
	}
	t := store.Turn{
		Model:     a.effectiveModel(),
		User:      "[context summary]",
		Assistant: summary,
		Usage:     result.Usage,
		Status:    "complete",
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if price, ok := a.modelPrice(t.Model); ok {
		if cost, ok := chat.EstimateCost(price, t.Usage); ok {
			t.EstimatedCost, t.CostSource = &cost, price.Source
		}
	}
	before := len(a.session.Turns)
	if e := a.history.SaveTurn(&a.session, t, nil); e != nil {
		a.problem(e)
		if len(a.session.Turns) == before {
			a.session.Turns = append(a.session.Turns, t)
		}
	}
	next := a.session
	next.ContextStart = len(next.Turns) - 1
	if e := a.history.State(&next); e != nil {
		a.problem(e)
		return
	}
	a.session = next
	a.line(fmt.Sprintf(a.tr("已将 %d 轮历史压缩为 1 条摘要。", "Compacted %d turns into 1 summary.", "%d ターンの履歴を 1 件の要約に圧縮しました。"), len(history)))
}

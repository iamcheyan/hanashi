package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
	"github.com/iamcheyan/hoshi/internal/theme"
	"golang.org/x/term"
)

type slashCommand struct {
	name string
	desc string
	subs []string
}

func (a *app) slashCommands() []slashCommand {
	thinkState := string(a.cfg.Thinking)
	if thinkState == "" {
		thinkState = "auto"
	}
	styleState := a.styleLabel(a.cfg.Style)
	indexState := a.tr("关闭", "off", "無効")
	if a.cfg.Index.Enabled {
		indexState = a.tr("开启", "on", "有効")
	}
	commands := []slashCommand{
		{"/harness", a.tr("工具权限", "Tool permissions", "ツール権限") + " [" + a.harnessMode() + "]", []string{store.HarnessChat, store.HarnessReadOnly, store.HarnessFull}},
		{"/settings", a.tr("打开设置菜单", "Open settings menu", "設定メニューを開く"), nil},
		{"/model", a.tr("选择或下载模型", "Select or download a model", "モデルを選択・ダウンロード"), nil},
		{"/thinking", a.tr("切换推理模式", "Change thinking mode", "思考モードを変更") + " [" + thinkState + "]", []string{"off", "on", "auto"}},
		{"/export", a.tr("导出会话", "Export a session", "会話を書き出す"), nil},
		{"/name", a.tr("设置当前会话名称", "Set session display name", "現在の会話名を設定"), nil},
		{"/session", a.tr("显示会话信息与统计", "Show session info and stats", "会話情報と統計を表示"), nil},
		{"/new", a.tr("新建会话", "Start a new session", "新しい会話を開始"), nil},
		{"/compact", a.tr("压缩上下文摘要", "Compact history into a summary", "文脈を要約圧縮"), nil},
		{"/tree", a.tr("切换会话分支", "Navigate session branches", "会話の分岐を移動"), nil},
		{"/fork", a.tr("从一条用户消息创建会话分支", "Fork at a user message", "ユーザーメッセージから分岐"), nil},
		{"/clone", a.tr("克隆当前会话分支", "Clone the active branch", "現在の分岐を複製"), nil},
		{"/resume", a.tr("恢复历史会话", "Resume a different session", "過去の会話を再開"), nil},
		{"/queue", a.tr("查看或管理任务队列", "View or manage queued prompts", "キューの確認・管理"), []string{"restore", "drop", "clear"}},
		{"/style", a.tr("回答风格", "Response style", "回答スタイル") + " [" + styleState + "]", []string{"brief", "normal", "detailed"}},
		{"/index", a.tr("工作区检索", "Workspace search", "ワークスペース検索") + " [" + indexState + "]", []string{"enable", "disable", "status", "build", "clear"}},
		{"/plugins", a.tr("安装、启用或停用插件", "Install, enable or disable plugins", "プラグインの導入・有効化・無効化"), nil},
		{"/web", a.tr("本地网页聊天服务", "Local web chat service", "ローカルWebチャット") + " [" + a.onOff(a.cfg.WebEnabled) + "]", []string{"on", "off"}},
		{"/update", a.tr("检查并安装最新版本", "Check for and install the latest release", "最新版を確認・インストール"), nil},
		{"/clear", a.tr("清屏，保留会话", "Clear screen, keep session", "画面を消去して会話を保持"), nil},
		{"/history", a.tr("搜索会话", "Search sessions", "会話を検索"), nil},
		{"/show", a.tr("查看对话内容", "Show conversation", "会話の内容を表示"), nil},
		{"/tokens", a.tr("查看 Token 用量", "Show token usage", "トークン使用量を表示"), nil},
		{"/config", a.tr("查看当前配置", "Show configuration", "現在の設定を表示"), nil},
		{"/image", a.tr("管理图片", "Manage images", "画像を管理"), []string{"paste", "list", "drop", "reuse"}},
		{"/editor", a.tr("外部编辑器编写长消息", "Edit a long message externally", "外部エディターで編集"), nil},
		{"/rename", a.tr("重命名会话", "Rename a session", "会話の名前を変更"), nil},
		{"/delete", a.tr("删除会话", "Delete a session", "会話を削除"), nil},
		{"/lang", a.tr("切换语言", "Change language", "言語を変更") + " [" + a.lang + "]", []string{"zh", "en", "ja"}},
		{"/theme", a.tr("切换配色主题", "Change color theme", "カラーテーマを変更") + " [" + a.cfg.Theme + "]", theme.Names()},
		{"/help", a.tr("查看命令与快捷键", "Show commands and shortcuts", "コマンドと操作を表示"), nil},
		{"/quit", a.tr("退出 Hoshi", "Quit Hoshi", "Hoshi を終了"), nil},
	}
	if pluginIsInstalled("xerj") {
		commands = slices.Insert(commands, 11, slashCommand{"/xerj", "XERJ · " + a.xerjModeLabel(), nil})
	}
	return commands
}

func (a *app) showHelp() {
	commands := a.slashCommands()
	rows := make([]infoRow, 0, len(commands))
	for _, c := range commands {
		rows = append(rows, infoRow{c.name, c.desc})
	}
	a.info(a.tr("命令", "Commands", "コマンド"), rows...)
	a.showHotkeys()
}

func (a *app) showHotkeys() {
	tr := a.tr
	a.info(tr("发送与中断", "Send and interrupt", "送信と中断"),
		infoRow{"Enter", tr("发送", "Send", "送信")},
		infoRow{"Esc → Enter", tr("插入换行（终端支持时也可用 Shift+Enter）", "Insert a newline (also Shift+Enter on supported terminals)", "改行（対応端末では Shift+Enter も可）")},
		infoRow{"Ctrl+C", tr("中断生成或取消草稿；空输入时连按两次退出", "Stop generation or cancel the draft. Press twice at an empty prompt to quit.", "生成を中断、または入力を取り消す。空欄で 2 回押すと終了。")},
		infoRow{"Ctrl+D", tr("向前删除，空输入时退出", "Delete forward, or quit at an empty prompt", "前方の文字を削除。空欄で終了")},
	)
	a.info(tr("光标与编辑", "Cursor and editing", "カーソルと編集"),
		infoRow{"← / → · Ctrl+B / F", tr("移动一个字符", "Move one character", "1 文字移動")},
		infoRow{"Alt+B / F · Alt/Ctrl+← / →", tr("按词移动", "Move by word", "単語単位で移動")},
		infoRow{"Home / End · Ctrl+A / E", tr("移到行首或行尾", "Move to the start or end of the line", "行頭・行末へ移動")},
		infoRow{"Backspace / Delete", tr("删除字符或附件", "Delete a character or attachment", "文字・添付を削除")},
		infoRow{"Ctrl+W / Alt+D", tr("向后或向前剪切一个词", "Cut the previous or next word", "前後の単語を切り取る")},
		infoRow{"Ctrl+U / K", tr("剪切到行首或行尾", "Cut to the start or end of the line", "行頭・行末まで切り取る")},
		infoRow{"Ctrl+Y", tr("粘回上次剪切的内容", "Paste the last cut", "直前の切り取りを貼り付ける")},
	)
	a.info(tr("历史与会话", "History and sessions", "履歴と会話"),
		infoRow{"↑ / ↓", tr("翻阅历史提问或选择命令建议", "Recall prompts or move through command suggestions", "過去の質問・コマンド候補を移動")},
		infoRow{"Ctrl+R", tr("搜索提问和命令，再按一次查找上一条", "Search prompts and commands. Press again for an older match.", "質問・コマンドを検索。再度押すと前の一致へ。")},
		infoRow{"↑ / ↓ · PgUp / PgDn", tr("在会话列表中移动", "Navigate the session picker", "会話一覧を移動")},
		infoRow{"Ctrl+S", tr("切换会话列表排序", "Change session sort order", "会話一覧の並び順を変更")},
		infoRow{"Enter / Esc", tr("确认或关闭选择器", "Confirm or close the picker", "選択を確定・閉じる")},
	)
	a.info(tr("命令与附件", "Commands and attachments", "コマンドと添付"),
		infoRow{"Tab", tr("补全命令", "Complete a command", "コマンドを補完")},
		infoRow{"Ctrl+T", tr("切换推理模式", "Cycle thinking mode", "思考モードを切り替える")},
		infoRow{"Esc", tr("Vim 开启时切换会话浏览和输入", "Switch between conversation browsing and input when Vim is enabled", "Vim 有効時に会話閲覧と入力を切り替え")},
		infoRow{"Vim", tr("h/l 左右移动，方向键逐步移动，j/k 翻页，g/G 到首尾，Esc 或 A 返回输入", "Move with h/l or arrows, page with j/k, jump with g/G, return with Esc or A", "h/l または矢印で移動、j/k でページ移動、g/G で先頭・末尾、Esc または A で入力に戻る")},
		infoRow{"Ctrl+G", tr("粘贴剪贴板图片", "Paste a clipboard image", "クリップボードの画像を貼り付ける")},
		infoRow{"@", tr("选择文件", "Choose a file", "ファイルを選ぶ")},
		infoRow{"Ctrl+X → Ctrl+E", tr("展开光标旁的粘贴块", "Expand the adjacent pasted block", "隣の貼り付けブロックを展開")},
		infoRow{"Ctrl+X → Ctrl+D", tr("删除最近加入的附件或粘贴块", "Remove the last added attachment or pasted block", "直近の添付・貼り付けブロックを削除")},
	)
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

func (a *app) restoreSession(s store.Session) {
	a.session = s
	a.draft = nil
	if a.editor != nil {
		var messages []string
		for _, turn := range s.Turns {
			messages = append(messages, turn.User)
		}
		a.editor.ResetHistory(messages, recallPrompt)
	}
}

func (a *app) openSession(s store.Session) {
	a.restoreSession(s)
	if a.chatWindow != nil {
		a.chatWindow.Reset()
	}
	if f, ok := a.out.(*os.File); ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
		fmt.Fprint(a.out, "\x1b[2J\x1b[H")
	}
	a.showRestoredSession()
	a.repaintFrame()
}

func (a *app) showRestoredSession() {
	a.line(a.session.ID + " · " + a.session.Name)
	a.showModel()
	a.showTurns(0)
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
	case "/harness":
		modes := []string{store.HarnessChat, store.HarnessReadOnly, store.HarnessFull}
		idx, err := a.editor.Select("Harness · "+a.harnessMode(), []string{
			"chat · " + a.tr("纯聊天", "Chat only", "チャット専用"),
			"readonly · " + a.tr("只读工具（默认）", "Read-only tools (default)", "読み取り専用（既定）"),
			"full · " + a.tr("完整工具权限", "Full tool access", "すべてのツール権限"),
		}, slices.Index(modes, a.harnessMode()))
		if err != nil || idx < 0 || idx >= len(modes) {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/web":
		modes := []string{"on", "off"}
		current := 1
		if a.cfg.WebEnabled {
			current = 0
		}
		idx, err := a.editor.Select(a.tr("本地网页聊天服务", "Local web chat service", "ローカル Web チャット")+" · "+a.onOff(a.cfg.WebEnabled)+" · "+webServiceDetails(a.cfg.WebAddr), []string{
			"on · " + a.tr("开启", "Start", "開始"),
			"off · " + a.tr("关闭", "Stop", "停止"),
		}, current)
		if err != nil || idx < 0 || idx >= len(modes) {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/style":
		modes := []string{"brief", "normal", "detailed"}
		current := a.cfg.Style
		if current == "" {
			current = "normal"
		}
		idx, err := a.editor.Select(a.tr("回答风格", "Response style", "回答スタイル")+" · "+a.styleLabel(current), []string{
			"brief · " + a.tr("简洁（直给结论、零废话）", "Brief (direct answer, no filler)", "簡潔（結論優先、無駄なし）"),
			"normal · " + a.tr("标准（模型默认，0 额外 Token）", "Normal (model default, 0 extra tokens)", "標準（モデル既定、追加トークンなし）"),
			"detailed · " + a.tr("详细（展开原理、边界与示例）", "Detailed (reasoning, edge cases & examples)", "詳細（理由・境界条件・具体例を展開）"),
		}, slices.Index(modes, current))
		if err != nil {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/index":
		modes := []string{"status", "enable"}
		labels := []string{a.tr("查看状态", "View status", "状態を見る"), a.tr("开启工作区检索", "Enable workspace search", "ワークスペース検索を有効にする")}
		if a.cfg.Index.Enabled {
			modes = []string{"status", "build", "clear", "disable"}
			labels = []string{labels[0], a.tr("建立或刷新索引", "Build or refresh the index", "索引を作成・更新"), a.tr("清除当前项目索引", "Clear this project’s index", "このプロジェクトの索引を削除"), a.tr("关闭工作区检索", "Disable workspace search", "ワークスペース検索を無効にする")}
		} else if a.cfg.Index.Endpoint == "" {
			labels[1] = a.tr("开启本机检索（首次下载约 38 MB）", "Enable local search (first download about 38 MB)", "ローカル検索を有効にする（初回約 38 MB）")
		}
		idx, err := a.editor.Select(a.tr("工作区检索 · 帮模型查找项目文件中的相关片段", "Workspace search · finds relevant passages in project files", "ワークスペース検索 · プロジェクト内の関連箇所を探す"), labels)
		if err != nil {
			return nil, false
		}
		if modes[idx] == "clear" && !a.confirm(labels[idx], labels[idx]) {
			return nil, false
		}
		return []string{modes[idx]}, true
	case "/plugins":
		a.pluginSettings()
		return nil, false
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
	if a.session.Pi != nil {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		changed, err := a.compactPiContext(ctx)
		if err != nil {
			a.problem(err)
		} else if changed {
			a.line(a.tr("已压缩上下文。", "Context compacted.", "文脈を圧縮しました。"))
		} else {
			a.line(a.tr("当前上下文较短，无需压缩。", "Current context is already short; nothing to compact.", "現在の文脈は短いため圧縮は不要です。"))
		}
		return
	}
	var history []chat.Pair
	start := min(max(a.session.ContextStart, 0), len(a.session.Turns))
	for _, t := range a.session.Turns[start:] {
		if (t.Status == "complete" || t.Status == "interrupted") && strings.TrimSpace(t.User) != "" && strings.TrimSpace(t.Assistant) != "" {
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
	req := chat.Request{Model: a.session.Model, Text: compactPrompt, History: history, Thinking: a.cfg.Thinking}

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
	if result.StopReason == "max_tokens" {
		a.line(a.tr("模型服务截断了摘要，已保留原上下文。", "The model service truncated the summary. The original context is preserved.", "モデルサービスが要約を打ち切りました。元の文脈を保持しました。"))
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

func (a *app) commandSuggestions(current string) []terminal.Completion {
	lead := strings.TrimLeft(current, " ")
	if !strings.HasPrefix(lead, "/") {
		return nil
	}
	indent := current[:len(current)-len(lead)]
	name, prefix, hasArgs := strings.Cut(strings.ToLower(lead), " ")
	commands := a.slashCommands()
	var results []terminal.Completion
	if hasArgs {
		for _, command := range commands {
			if command.name != name {
				continue
			}
			for _, sub := range command.subs {
				if strings.HasPrefix(sub, strings.TrimLeft(prefix, " ")) {
					value := name + " " + sub
					results = append(results, terminal.Completion{Value: indent + value, Label: value})
				}
			}
			return results
		}
		return nil
	}

	type match struct {
		command slashCommand
		score   int
	}
	var matches []match
	for _, command := range commands {
		if score, ok := commandMatch(name[1:], command.name[1:]); ok {
			matches = append(matches, match{command, score})
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int { return cmp.Compare(a.score, b.score) })
	for _, item := range matches {
		command := item.command
		results = append(results, terminal.Completion{Value: indent + command.name + " ", Label: fmt.Sprintf("%-12s %s", command.name, command.desc)})
	}
	return results
}

// commandMatch rewards exact, consecutive, early, and word-boundary matches.
func commandMatch(query, name string) (int, bool) {
	if query == "" {
		return 0, true
	}
	score, last, run := 0, -1, 0
	for i := range len(query) {
		distance := strings.IndexByte(name[last+1:], query[i])
		if distance < 0 {
			return 0, false
		}
		index := last + 1 + distance
		if distance == 0 {
			run++
			score -= run * 50
		} else {
			run = 0
			if last >= 0 {
				score += distance * 20
			}
		}
		if index == 0 || name[index-1] == '-' {
			score -= 100
		}
		score += index
		last = index
	}
	if query == name {
		score -= 1000
	}
	return score, true
}

func (a *app) showTurns(start int) {
	if start == len(a.session.Turns) {
		return
	}
	a.accent(a.tr("对话记录", "Transcript", "会話記録"))
	a.writeTurns(a.out, start, a.replySize != nil, a.line, a.formatReply)
}

func (a *app) writeTurns(out io.Writer, start int, showPrompt bool, status func(string), formatReply func(string) string) {
	for i, turn := range a.session.Turns[start:] {
		if i > 0 {
			fmt.Fprintln(out)
		}
		status(fmt.Sprintf("#%d · %s · %s · %s", start+i+1, turn.Timestamp, turn.Model, turn.Status))
		if showPrompt {
			if a.color {
				fmt.Fprint(out, "\x1b["+theme.Current().Accent+"m"+terminal.PromptPrefix+"\x1b[0m")
			} else {
				fmt.Fprint(out, terminal.PromptPrefix)
			}
		}
		fmt.Fprintln(out, clean(historyPrompt(turn.User)))
		for j, img := range turn.Attachments {
			status(fmt.Sprintf("  #%d %s · %d×%d · %d B", j+1, img.Name, img.Width, img.Height, img.Size))
		}
		fmt.Fprint(out, formatReply(turn.Assistant))
	}
}

func (a *app) browseTranscript(width int) string {
	if len(a.session.Turns) == 0 {
		return a.tr("当前会话还没有消息。", "No messages in this conversation yet.", "この会話にはまだメッセージがありません。")
	}
	var transcript strings.Builder
	a.writeTurns(&transcript, 0, true, func(status string) {
		fmt.Fprintln(&transcript, a.statusText(status))
	}, func(reply string) string {
		if a.markdown == nil {
			return clean(reply) + "\n"
		}
		return safeMarkdownOutput(a.markdown.render(clean(reply), width, a.color))
	})
	return transcript.String()
}

func (a *app) sessionInfo() {
	tr := a.tr
	rows := []infoRow{{tr("名称", "Name", "名前"), a.session.Name}, {"ID", a.session.ID},
		{tr("模型", "Model", "モデル"), a.effectiveModel()}, {tr("供应商", "Provider", "プロバイダー"), a.cfg.Provider}}
	if a.history.Enabled && len(a.session.Turns) > 0 {
		rows = append(rows, infoRow{tr("记录文件", "Transcript", "記録ファイル"), filepath.Join(a.history.Root, a.session.ID, "turns.jsonl")})
	}
	a.info(tr("会话信息", "Session Info", "会話情報"), rows...)
	active := len(a.session.Turns) - min(a.session.ContextStart, len(a.session.Turns))
	a.info(tr("消息", "Messages", "メッセージ"),
		infoRow{tr("总轮次", "Turns", "ターン数"), fmt.Sprint(len(a.session.Turns))},
		infoRow{tr("上下文轮次", "In context", "文脈内"), fmt.Sprint(active)})
	a.showUsage()
}

func (a *app) settingsMenu() {
	commands := []string{"/model", "/thinking", "/harness", "/style", "/plugins", "/web", "/lang", "/theme", "/config"}
	if pluginIsInstalled("xerj") {
		commands = slices.Insert(commands, 4, "/xerj")
	}
	selected := 0
	for {
		labels := make([]string, len(commands))
		for _, entry := range a.slashCommands() {
			if i := slices.Index(commands, entry.name); i >= 0 {
				labels[i] = entry.name + " · " + entry.desc
			}
		}
		i, err := a.editor.Select(a.tr("设置", "Settings", "設定"), labels, selected)
		if err != nil {
			return
		}
		selected = i
		if commands[i] == "/xerj" {
			a.xerjSettings()
		} else {
			a.command(commands[i])
		}
	}
}

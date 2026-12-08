package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/iamcheyan/hanashi/internal/store"
	"github.com/iamcheyan/hanashi/internal/terminal"
)

func (a *app) commandMenu() bool {
	names := []string{"/model", "/new", "/session", "/history", "/show", "/rename", "/delete", "/clear", "/image", "/editor", "/export", "/lang", "/think", "/tokens", "/config", "/exit"}
	labels := []string{
		a.tr("选择或下载模型", "Select or download a model", "モデルを選択・ダウンロード"),
		a.tr("新建会话", "Start a new session", "新しい会話を開始"),
		a.tr("继续会话", "Resume a session", "会話を再開"),
		a.tr("搜索会话", "Search sessions", "会話を検索"),
		a.tr("查看对话内容", "Show conversation", "会話の内容を表示"),
		a.tr("重命名会话", "Rename a session", "会話の名前を変更"),
		a.tr("删除会话", "Delete a session", "会話を削除"),
		a.tr("清空模型上下文", "Clear model context", "モデルの文脈を消去"),
		a.tr("管理图片", "Manage images", "画像を管理"),
		a.tr("用外部编辑器编写长消息", "Edit a long message externally", "外部エディターで長文を編集"),
		a.tr("导出会话", "Export a session", "会話を書き出す"),
		a.tr("切换语言", "Change language", "言語を変更"),
		a.tr("切换推理模式", "Change thinking mode", "思考モードを変更"),
		a.tr("查看 Token 用量", "Show token usage", "トークン使用量を表示"),
		a.tr("查看当前配置", "Show configuration", "現在の設定を表示"),
		a.tr("退出 Hanashi", "Exit Hanashi", "Hanashi を終了"),
	}
	for i, name := range names {
		labels[i] = name + " · " + labels[i]
	}
	idx, err := a.editor.Select(a.tr("选择命令（↑↓、Enter、Esc）", "Choose a command (↑↓, Enter, Esc)", "コマンドを選択（↑↓、Enter、Esc）"), labels)
	return err != nil || a.command(names[idx])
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
	case "/exit":
		return nil, a.confirm(a.tr("退出 Hanashi？", "Exit Hanashi?", "Hanashi を終了しますか？"), a.tr("退出", "Exit", "終了"))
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
	file, err := os.CreateTemp("", "hanashi-message-*.txt")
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

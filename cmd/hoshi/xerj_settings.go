package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/iamcheyan/hoshi/internal/store"
)

func (a *app) xerjModeLabel() string {
	if a.cfg.Eco && a.cfg.Index.Enabled {
		return a.tr("Eco 暂停 · 索引保留", "Paused by Eco · index kept", "Eco により一時停止 · 索引保持")
	}
	if a.cfg.Index.Enabled {
		return a.tr("已开启", "On", "有効")
	}
	return a.tr("已关闭", "Off", "無効")
}

func (a *app) xerjSettings() {
	if a.cfg.Eco || a.cfg.Style == store.StyleChatOnly {
		if a.cfg.Eco {
			a.line(a.tr("Eco 模式已暂停 XERJ。关闭 Eco 后会自动恢复，索引会保留。", "XERJ is paused by Eco. It resumes when Eco is off; the index is kept.", "Eco モード中は XERJ を一時停止します。Eco を無効にすると再開し、索引は保持されます。"))
		} else {
			a.line(a.tr("纯聊天模式不会调用 XERJ。切换到标准回答风格后即可使用。", "Chat Only does not use XERJ. Switch to a tool-enabled response style to use it.", "チャット専用モードでは XERJ を使いません。ツール対応スタイルに切り替えてください。"))
		}
		return
	}
	tr := a.tr
	choices := []string{
		tr("开启 · 按需搜索项目", "Turn on · Search the project on demand", "有効にする · 必要に応じてプロジェクトを検索"),
		tr("关闭并清除项目检索数据", "Turn off and clear project search data", "無効にしてプロジェクト検索データを削除"),
	}
	choice, err := a.editor.Select("XERJ · "+a.xerjModeLabel(), choices)
	if err != nil || choice < 0 {
		return
	}
	if choice == 0 {
		a.setIndexEnabled(true)
		return
	}
	if !a.confirm(choices[1], tr("关闭并永久删除", "Turn off and permanently delete", "無効にして完全に削除")) {
		return
	}
	if err := a.clearXerj(); err != nil {
		a.problem(err)
		return
	}
	a.line(tr("XERJ 已关闭并清除。", "XERJ is off and its local project-search data has been cleared.", "XERJ を無効にしてプロジェクト検索データを削除しました。"))
}

func (a *app) saveXerjEnabled(enabled bool) error {
	if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
		p.IndexEnabled = &enabled
		return nil
	}); err != nil {
		return err
	}
	a.cfg.Index.Enabled = enabled
	return nil
}

func (a *app) disableXerjForEco() {
	a.indexMu.Lock()
	if a.index != nil {
		a.index.stopXerj()
	}
	a.indexMu.Unlock()
}

func (a *app) clearXerj() error {
	if !filepath.IsAbs(a.cfg.StateDir) || filepath.Dir(a.cfg.StateDir) == a.cfg.StateDir {
		return errors.New("XERJ state directory is unavailable")
	}
	root, err := os.OpenRoot(a.cfg.StateDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if root != nil {
		defer root.Close()
	}
	if err := a.saveXerjEnabled(false); err != nil {
		return err
	}
	a.indexMu.Lock()
	defer a.indexMu.Unlock()
	if a.index != nil {
		a.index.stopXerj()
		a.index = nil
	}
	if root == nil {
		return nil
	}
	var failures error
	for _, name := range []string{"xerj", "index"} {
		if err := root.RemoveAll(name); err != nil {
			failures = errors.Join(failures, fmt.Errorf("could not clear XERJ %s: %w", name, err))
		}
	}
	return failures
}

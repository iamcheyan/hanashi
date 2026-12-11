package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/iamcheyan/hoshi/internal/store"
)

func (a *app) xerjModeLabel() string {
	if a.downloads != nil {
		if job, ok := a.downloads.Status("xerj"); ok && !job.Finished {
			return a.tr("正在下载", "Downloading", "ダウンロード中")
		}
	}
	if a.cfg.Index.Enabled {
		return a.tr("已开启", "On", "有効")
	}
	return a.tr("已关闭", "Off", "無効")
}

func (a *app) xerjSettings() {
	if a.cfg.Style == store.StyleChatOnly {
		a.line(a.tr("纯聊天模式不会调用 XERJ。切换到其他回答风格后即可使用。", "Chat Only does not use XERJ. Switch to another response style to use it.", "チャット専用モードでは XERJ を使いません。他の回答スタイルに切り替えてください。"))
		return
	}
	tr := a.tr
	choices := []string{
		tr("开启 · 按需搜索项目", "Turn on · Search the project on demand", "有効にする · 必要に応じてプロジェクトを検索"),
		tr("关闭 · 保留已下载数据", "Turn off · Keep downloaded data", "無効にする · ダウンロード済みデータを保持"),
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
	if choice == 1 {
		if a.downloads != nil {
			a.downloads.CancelAndWait("xerj")
			a.downloads.Consume("xerj")
		}
		if err := a.saveXerjEnabled(false); err != nil {
			a.problem(err)
			return
		}
		a.line(tr("XERJ 已关闭，已下载数据会保留。", "XERJ is off. Downloaded data is kept.", "XERJ を無効にしました。ダウンロード済みデータは保持されます。"))
		return
	}
	if !a.confirm(choices[2], tr("关闭并永久删除", "Turn off and permanently delete", "無効にして完全に削除")) {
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

func (a *app) clearXerj() error {
	if a.downloads != nil {
		a.downloads.CancelAndWait("xerj")
		a.downloads.Consume("xerj")
	}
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

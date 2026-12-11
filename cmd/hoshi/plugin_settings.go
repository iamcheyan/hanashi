package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func (a *app) refreshPluginState(id string, enabled bool) error {
	switch id {
	case "vim-browser":
		var policy *terminal.BrowserPolicy
		if enabled {
			root, err := pluginManager().PackagePath(id)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(filepath.Join(root, "browser.json"))
			if err != nil {
				return err
			}
			parsed, err := terminal.ParseBrowserPolicy(data)
			if err != nil {
				return err
			}
			policy = &parsed
		}
		if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error { p.VimMode = &enabled; return nil }); err != nil {
			return err
		}
		a.editor.BrowserPolicy = policy
		a.editor.VimMode = enabled
		a.cfg.VimMode = enabled
	case "xerj":
		if err := a.saveXerjEnabled(enabled); err != nil {
			return err
		}
	case "web-chat":
		if !enabled {
			if err := stopDetachedWebService(a.cfg); err != nil {
				return err
			}
		}
		if enabled {
			cfg := a.cfg
			cfg.WebEnabled = true
			if err := startDetachedWebService(cfg, a.history, a.backend, a.session.Model, a.lang); err != nil {
				return err
			}
		}
		if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error { p.WebEnabled = &enabled; return nil }); err != nil {
			if enabled {
				_ = stopDetachedWebService(a.cfg)
			}
			return err
		}
		a.cfg.WebEnabled = enabled
	}
	return nil
}

func (a *app) pluginSettings() {
	if !a.interactive || a.editor == nil {
		_ = runPlugins([]string{"list"}, a.out, a.out)
		return
	}
	items, err := pluginManager().List()
	if err != nil {
		a.problem(err)
		return
	}
	labels := make([]string, len(items))
	selected := make([]bool, len(items))
	for i, item := range items {
		state := a.tr("未安装", "not installed", "未導入")
		if item.Version != "" {
			state = a.tr("已停用", "disabled", "無効")
			if item.Enabled {
				state = a.tr("已启用", "enabled", "有効")
			}
		}
		labels[i] = fmt.Sprintf("%s · %s", pluginDisplayName(item), state)
		selected[i] = item.Enabled
	}
	desired, err := a.editor.Checklist(a.tr("插件：空格切换，回车应用", "Plugins: Space toggles, Enter applies", "プラグイン：Space で切替、Enter で適用"), labels, selected)
	if err != nil {
		return
	}
	needsDownload := false
	for i, item := range items {
		if item.Version == "" && desired[i] {
			needsDownload = true
			break
		}
	}
	if needsDownload && !a.confirm(a.tr("下载并启用所选插件？插件以当前用户权限运行。", "Download and enable the selected plugins? Plugins run with your user permissions.", "選択したプラグインをダウンロードして有効化しますか？現在のユーザー権限で動作します。"), a.tr("下载并启用", "Download and enable", "ダウンロードして有効化")) {
		return
	}
	manager := pluginManager()
	for i, item := range items {
		if desired[i] == item.Enabled {
			continue
		}
		if item.Version == "" && desired[i] {
			id := item.ID
			a.startBackground("plugin-"+id, a.tr("下载并启用", "Download and enable", "ダウンロードして有効化")+" · "+item.Name, func(ctx context.Context, report func(string, int64, int64)) (any, error) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
				defer cancel()
				m := pluginManager()
				m.Progress = report
				if err := m.InstallFromURL(ctx, id, "", "", ""); err != nil {
					return nil, err
				}
				return nil, m.SetEnabled(id, true)
			}, func(_ any, jobErr error) string {
				if jobErr != nil {
					return jobErr.Error()
				}
				if refreshErr := a.refreshPluginState(id, true); refreshErr != nil {
					_ = pluginManager().SetEnabled(id, false)
					a.notifyTask(refreshErr.Error(), refreshErr)
					return ""
				}
				return pluginDisplayName(item) + " · " + a.tr("已启用", "enabled", "有効")
			})
			continue
		}
		if err := manager.SetEnabled(item.ID, desired[i]); err != nil {
			a.problem(err)
			continue
		}
		if err := a.refreshPluginState(item.ID, desired[i]); err != nil {
			_ = manager.SetEnabled(item.ID, item.Enabled)
			_ = a.refreshPluginState(item.ID, item.Enabled)
			a.problem(err)
		}
	}
}

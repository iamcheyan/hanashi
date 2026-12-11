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
	for {
		items, err := pluginManager().List()
		if err != nil {
			a.problem(err)
			return
		}
		labels := make([]string, 0, len(items))
		for _, item := range items {
			state := a.tr("未安装", "not installed", "未導入")
			if item.Version != "" {
				state = a.tr("已停用", "disabled", "無効")
				if item.Enabled {
					state = a.tr("已启用", "enabled", "有効")
				}
			}
			labels = append(labels, fmt.Sprintf("%s · %s", item.Name, state))
		}
		choice, err := a.editor.Select(a.tr("插件", "Plugins", "プラグイン"), labels)
		if err != nil || choice < 0 || choice >= len(items) {
			return
		}
		item := items[choice]
		actions := []string{a.tr("下载并启用", "Download and enable", "ダウンロードして有効化")}
		if item.Version != "" {
			toggle := a.tr("启用", "Enable", "有効化")
			if item.Enabled {
				toggle = a.tr("停用", "Disable", "無効化")
			}
			actions = []string{toggle, a.tr("卸载（保留会话与索引）", "Uninstall (keep sessions and indexes)", "削除（会話と索引を保持）")}
		}
		action, err := a.editor.Select(item.Name, actions)
		if err != nil || action < 0 || action >= len(actions) {
			continue
		}
		if item.Version == "" {
			if !a.confirm(a.tr("从 iamcheyan/hoshi 的 GitHub Release 下载此插件并启用？插件以当前用户权限运行。", "Download this plugin from iamcheyan/hoshi GitHub Releases and enable it? Plugins run with your user permissions.", "iamcheyan/hoshi の GitHub Release からダウンロードして有効化しますか？プラグインは現在のユーザー権限で動作します。"), actions[0]) {
				continue
			}
			a.startBackground("plugin-"+item.ID, actions[0]+" · "+item.Name, func(ctx context.Context, report func(string, int64, int64)) (any, error) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
				defer cancel()
				manager := pluginManager()
				manager.Progress = report
				if err := manager.InstallFromURL(ctx, item.ID, "", "", ""); err != nil {
					return nil, err
				}
				return nil, manager.SetEnabled(item.ID, true)
			}, func(_ any, err error) string {
				if err != nil {
					return err.Error()
				}
				if err = a.refreshPluginState(item.ID, true); err != nil {
					_ = pluginManager().SetEnabled(item.ID, false)
					_ = a.refreshPluginState(item.ID, false)
					a.notifyTask(err.Error(), err)
					return ""
				}
				return item.Name + " · " + a.tr("已启用", "enabled", "有効")
			})
			return
		}
		if action == 1 {
			if !a.confirm(actions[1], item.Name) {
				continue
			}
			if err := a.refreshPluginState(item.ID, false); err != nil {
				a.problem(err)
				continue
			}
			a.problem(pluginManager().Remove(item.ID))
			continue
		}
		enabled := !item.Enabled
		if err := pluginManager().SetEnabled(item.ID, enabled); err != nil {
			a.problem(err)
			continue
		}
		if err := a.refreshPluginState(item.ID, enabled); err != nil {
			_ = pluginManager().SetEnabled(item.ID, !enabled)
			_ = a.refreshPluginState(item.ID, !enabled)
			a.problem(err)
		}
	}
}

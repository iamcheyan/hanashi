package main

import "github.com/iamcheyan/hoshi/internal/store"

func (a *app) rememberStartupWithHarness(opt store.Options) {
	a.rememberStartup(opt)
	if opt.Harness != "" {
		a.problem(a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
			p.Harness = a.cfg.Harness
			return nil
		}))
	}
}

func (a *app) harnessMode() string {
	if a.cfg.Harness == "" {
		return store.HarnessReadOnly
	}
	return a.cfg.Harness
}

func (a *app) showHarness() {
	mode := a.harnessMode()
	a.line("Harness: " + mode)
	if mode == store.HarnessFull {
		a.line(a.tr("full：工作区外写入和每次 shell 执行都需确认；确认不是沙箱。", "full: outside-workspace writes and every shell run require approval; approval is not a sandbox.", "full：ワークスペース外への書き込みと shell 実行ごとに確認します。確認はサンドボックスではありません。"))
	}
}

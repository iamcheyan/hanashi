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

func (a *app) showHarness() { a.line("Harness: " + a.harnessMode()) }

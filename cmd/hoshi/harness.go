package main

import (
	"slices"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
)

func selectPiToolDefinitions(cfg store.Settings) []chat.ToolDefinition {
	available := workspaceTools
	if cfg.Harness == store.HarnessFull {
		available = append(slices.Clone(available), fullTools...)
	}
	var selected []chat.ToolDefinition
	for _, name := range cfg.PiDefaultTools {
		lookup := name
		if name == "bash" {
			lookup = "shell"
		}
		for _, tool := range available {
			if tool.Name == lookup {
				tool.Name = name
				selected = append(selected, tool)
				break
			}
		}
	}
	return selected
}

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
		a.line(a.tr("full：shell 命令按 Pi 的方式直接执行；工作区内写入直接执行，工作区外写入需逐次确认。确认不是沙箱。", "full: shell commands run directly like Pi; writes inside the workspace run directly, and writes outside require per-operation approval. Approval is not a sandbox.", "full：shell コマンドは Pi と同様に直接実行し、ワークスペース内の書き込みも直接実行します。外部への書き込みは都度確認します。確認はサンドボックスではありません。"))
	}
}

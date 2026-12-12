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
		a.line(a.tr("full：工作区内写入直接执行；工作区外写入需确认。只读命令直接执行，删除、修改、联网或无法判定的 shell 命令需确认；确认不是沙箱。", "full: writes inside the workspace run directly; writes outside require approval. Read-only commands run directly; destructive, remote, or unrecognized shell commands require approval. Approval is not a sandbox.", "full：ワークスペース内への書き込みは直接実行、外は確認します。読み取り専用コマンドは直接実行、破壊的・遠隔・判定不能な shell は確認します。確認はサンドボックスではありません。"))
	}
}

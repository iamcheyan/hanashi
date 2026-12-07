package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"time"

	"github.com/iamcheyan/hanashi/internal/chat"
)

type modelChoice struct {
	id, label string
	ready     bool
}

type modelPicker func(string, []string) (int, error)

func (a *app) chooseModel() (string, bool) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if a.editor == nil {
		return "", false
	}
	return a.modelMenu(ctx, func(title string, labels []string) (int, error) {
		return a.editor.Select(title, labels)
	})
}

func (a *app) modelChoices(ctx context.Context) ([]modelChoice, error) {
	choices := make(map[string]modelChoice)
	b, compatible := a.backend.(*chat.OpenAI)
	local := compatible && b.LocalOllama()
	add := func(id, label string, ready bool) {
		choices[id] = modelChoice{id: id, label: label, ready: ready}
	}
	if local {
		add("qwen3:4b-instruct", a.tr("约 2.5 GB · 4B", "about 2.5 GB · 4B", "約 2.5 GB · 4B"), false)
		add("qwen2.5:1.5b", a.tr("约 1 GB · 1.5B", "about 1 GB · 1.5B", "約 1 GB · 1.5B"), false)
	}
	for alias, m := range a.cfg.Models {
		add(m.ID, alias, !local)
	}
	if a.session.Model != "" {
		if _, exists := choices[a.session.Model]; !exists {
			add(a.session.Model, "", !local)
		}
	}
	if compatible {
		listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		installed, err := b.ListModels(listCtx)
		if err != nil {
			// Configured remote IDs remain selectable when /models is unavailable.
			if local || len(choices) == 0 {
				return nil, err
			}
		} else {
			available := make(map[string]bool, len(installed))
			for _, id := range installed {
				available[id] = true
				c := choices[id]
				c.id, c.ready = id, true
				choices[id] = c
			}
			if local {
				for id, choice := range choices {
					effective := b.EffectiveModel(id, a.cfg.Thinking)
					choice.ready = available[effective] || available[effective+":latest"]
					choices[id] = choice
				}
			}
		}
	}
	keys := make([]string, 0, len(choices))
	for id := range choices {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	result := make([]modelChoice, 0, len(keys))
	for _, id := range keys {
		result = append(result, choices[id])
	}
	return result, nil
}

func (a *app) modelMenu(ctx context.Context, pick modelPicker) (string, bool) {
	for ctx.Err() == nil {
		choices, err := a.modelChoices(ctx)
		if err != nil {
			a.problem(err)
			if b, ok := a.backend.(*chat.OpenAI); ok && b.LocalOllama() {
				a.line(a.tr("启动 Ollama 后再运行 hanashi model。", "Start Ollama, then run hanashi model.", "Ollama を起動してから hanashi model を実行してください。"))
			}
			return "", false
		}
		b, compatible := a.backend.(*chat.OpenAI)
		local := compatible && b.LocalOllama()
		labels := make([]string, 0, len(choices)+1)
		for _, c := range choices {
			label := c.id
			if c.label != "" {
				label += " · " + c.label
			}
			if local {
				status := a.tr("未下载", "not downloaded", "未ダウンロード")
				if c.ready {
					status = a.tr("已下载", "downloaded", "ダウンロード済み")
				}
				label += " · " + status
			}
			if c.id == a.session.Model {
				label += a.tr(" · 当前", " · current", " · 現在")
			}
			labels = append(labels, label)
		}
		labels = append(labels, a.tr("输入模型 ID 或别名", "Enter a model ID or alias", "モデル ID または別名を入力"), a.tr("返回", "Back", "戻る"))
		idx, err := pick(a.tr("模型（↑↓ + Enter，Esc 取消）", "Models (↑↓ + Enter, Esc cancels)", "モデル（↑↓ + Enter、Esc で取消）"), labels)
		if err != nil || idx < 0 || idx > len(choices) {
			return "", false
		}
		if idx == len(choices) {
			id, ok := a.promptText(a.tr("输入模型 ID 或别名", "Enter a model ID or alias", "モデル ID または別名を入力"))
			if !ok || id == "" {
				return "", false
			}
			id, err := a.cfg.ResolveModel(id)
			if err != nil {
				a.problem(err)
				continue
			}
			return id, true
		}
		c := choices[idx]
		if !local || c.ready {
			return c.id, true
		}
		action, err := pick(c.id, []string{
			a.tr("下载并设为当前模型", "Download and select", "ダウンロードして選択"),
			a.tr("仅下载", "Download only", "ダウンロードのみ"),
			a.tr("返回", "Back", "戻る"),
		})
		if err != nil {
			return "", false
		}
		if action < 0 || action > 1 {
			continue
		}
		download := b.EffectiveModel(c.id, a.cfg.Thinking)
		a.line(a.tr("正在下载 ", "Downloading ", "ダウンロード中 ") + download + a.tr("（Ctrl+C 取消）", " (Ctrl+C cancels)", "（Ctrl+C で取消）"))
		last := time.Time{}
		err = b.PullModel(ctx, download, func(done, total int64) {
			if time.Since(last) >= time.Second || done == total {
				a.line(fmt.Sprintf("%.1f / %.1f MiB", float64(done)/(1<<20), float64(total)/(1<<20)))
				last = time.Now()
			}
		})
		if err != nil {
			a.problem(err)
			continue
		}
		a.line(a.tr("模型已就绪：", "Model ready: ", "モデルの準備完了：") + download)
		if action == 0 {
			return c.id, true
		}
	}
	return "", false
}

func (a *app) selectModel(model string) error {
	next := a.session
	next.Model = model
	if err := a.history.State(&next); err != nil {
		return err
	}
	a.session = next
	err := a.history.SaveModel(model)
	a.showModel()
	return err
}

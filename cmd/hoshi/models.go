package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

type modelChoice struct {
	id, label string
	ready     bool
	endpoint  string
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
	if a.cfg.Provider == chat.NPUProvider {
		return []modelChoice{{id: a.cfg.Model, label: "Intel NPU · OpenVINO", ready: true}}, nil
	}
	var ollama *chat.OpenAI
	if current, ok := a.backend.(*chat.OpenAI); !ok || !current.LocalOllama() {
		ollama = chat.NewOpenAIWithReadTimeout("http://localhost:11434/v1/chat/completions", a.cfg.Stream, a.cfg.ResponseTimeout)
	}
	choices, err := a.modelChoicesWithOllama(ctx, ollama)
	discovered := a.providerModelChoices(ctx)
	if len(discovered) != 0 {
		err = nil
	}
	return append(choices, discovered...), err
}

func (a *app) modelChoicesWithOllama(ctx context.Context, ollama *chat.OpenAI) ([]modelChoice, error) {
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
	var listErr error
	if compatible {
		listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		installed, err := b.ListModels(listCtx)
		if err != nil {
			if provider, ok := chat.ProviderForEndpoint(a.cfg.Endpoint); ok && len(choices) == 0 {
				add(provider.Model, a.tr(" · 列表不可用，建议 ID", " · index unavailable, suggested ID", " · 一覧取得不可・推奨 ID"), true)
			}
			// Configured remote IDs remain selectable when /models is unavailable.
			if local || len(choices) == 0 {
				listErr = err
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
	var discovered []modelChoice
	if ollama != nil {
		probeCtx, cancel := context.WithTimeout(ctx, time.Second)
		installed, err := ollama.ListModels(probeCtx)
		cancel()
		if err == nil {
			seen := make(map[string]bool)
			for _, id := range installed {
				if !seen[id] {
					discovered = append(discovered, modelChoice{id: id, label: "Ollama", ready: true, endpoint: "http://localhost:11434/v1/chat/completions"})
					seen[id] = true
				}
			}
		}
	}
	if listErr != nil && len(discovered) == 0 {
		return nil, listErr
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
	sort.Slice(discovered, func(i, j int) bool { return discovered[i].id < discovered[j].id })
	return append(result, discovered...), nil
}

func (a *app) modelMenu(ctx context.Context, pick modelPicker) (string, bool) {
	for ctx.Err() == nil {
		loading := terminal.NewProgress(a.out, a.tr("正在获取模型列表", "Loading models", "モデル一覧を取得中"))
		choices, err := a.modelChoices(ctx)
		loading.Close()
		if ctx.Err() != nil {
			return "", false
		}
		if err != nil {
			a.problem(err)
			if b, ok := a.backend.(*chat.OpenAI); ok && b.LocalOllama() {
				a.line(a.tr("启动 Ollama 后再运行 hoshi model。", "Start Ollama, then run hoshi model.", "Ollama を起動してから hoshi model を実行してください。"))
			}
			return "", false
		}
		b, compatible := a.backend.(*chat.OpenAI)
		local := compatible && b.LocalOllama()
		labels := make([]string, 0, len(choices)+1)
		for _, c := range choices {
			label := c.id
			if c.endpoint == "" && a.cfg.Provider == "openai" {
				if provider, ok := chat.ProviderForEndpoint(a.cfg.Endpoint); ok {
					label += " · " + provider.Name
				}
			}
			if c.label != "" {
				label += " · " + c.label
			}
			if local && c.endpoint == "" {
				label += " · Ollama"
				status := a.tr("未下载", "not downloaded", "未ダウンロード")
				if c.ready {
					status = a.tr("已下载", "downloaded", "ダウンロード済み")
				}
				label += " · " + status
			}
			if c.endpoint == "" && c.id == a.session.Model {
				label += a.tr(" · 当前", " · current", " · 現在")
			}
			labels = append(labels, label)
		}
		searchEnabled := local && ollamaSearchPluginEnabled()
		if searchEnabled {
			labels = append(labels, a.tr("搜索 Ollama 模型库…", "Search Ollama Library…", "Ollama ライブラリを検索…"))
		}
		labels = append(labels, a.tr("输入模型 ID 或别名", "Enter a model ID or alias", "モデル ID または別名を入力"), a.tr("返回", "Back", "戻る"))
		idx, err := pick(a.tr("模型（↑↓ + Enter，Esc 取消）", "Models (↑↓ + Enter, Esc cancels)", "モデル（↑↓ + Enter、Esc で取消）"), labels)
		aliasIndex := len(choices) + boolInt(searchEnabled)
		if err != nil || idx < 0 || idx > aliasIndex+1 {
			return "", false
		}
		if idx == aliasIndex+1 {
			return "", false
		}
		var c modelChoice
		if searchEnabled && idx == len(choices) {
			query, ok := a.promptText(a.tr("搜索 Ollama 模型", "Search Ollama models", "Ollama モデルを検索"))
			if !ok || strings.TrimSpace(query) == "" {
				continue
			}
			results, searchErr := searchOllamaModels(ctx, query)
			if searchErr != nil {
				a.problem(searchErr)
				continue
			}
			if len(results) == 0 {
				a.line(a.tr("没有找到匹配模型。", "No matching models found.", "一致するモデルがありません。"))
				continue
			}
			resultLabels := make([]string, 0, len(results))
			for _, result := range results {
				resultLabels = append(resultLabels, result.Model+" · "+result.Summary)
			}
			selected, selectErr := pick(a.tr("Ollama 模型库", "Ollama Library", "Ollama ライブラリ"), resultLabels)
			if selectErr != nil || selected < 0 || selected >= len(results) {
				continue
			}
			c = modelChoice{id: results[selected].Model, label: "Ollama Library"}
		} else if idx == aliasIndex {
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
		if !(searchEnabled && idx == len(choices)) {
			c = choices[idx]
		}
		if c.endpoint != "" {
			if err := a.useOpenAIEndpoint(c.endpoint, c.id); err != nil {
				a.problem(err)
				continue
			}
			return c.id, true
		}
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
		jobID := "ollama-model:" + download
		if a.downloads == nil {
			a.downloads = newBackgroundManager()
		}
		if !a.downloads.Start(jobID, download, func(jobCtx context.Context, report func(string, int64, int64)) (any, error) {
			err := b.PullModel(jobCtx, download, func(event chat.ModelPullProgress) {
				label := a.tr("正在准备模型", "Preparing model", "モデルを準備中")
				switch {
				case event.Total > 0:
					label = a.tr("下载模型层", "Downloading layer", "レイヤーをダウンロード中")
					digest := strings.TrimPrefix(event.Digest, "sha256:")
					if digest != "" {
						label += " " + digest[:min(12, len(digest))]
					}
				case strings.Contains(event.Status, "verifying"):
					label = a.tr("正在校验模型", "Verifying model", "モデルを検証中")
				case strings.Contains(event.Status, "writing"):
					label = a.tr("正在保存模型", "Saving model", "モデルを保存中")
				case strings.Contains(event.Status, "manifest"):
					label = a.tr("正在获取模型清单", "Fetching model manifest", "モデルマニフェストを取得中")
				}
				report(label, event.Completed, event.Total)
			})
			return nil, err
		}, func(_ any, err error) string {
			if err != nil {
				return a.tr("模型下载失败：", "Model download failed: ", "モデルのダウンロードに失敗しました：") + err.Error()
			}
			if action == 0 && a.interactive {
				if selectErr := a.saveSelectedModel(c.id); selectErr != nil {
					a.notifyTask(selectErr.Error(), selectErr)
					return ""
				}
			}
			return a.tr("模型已就绪：", "Model ready: ", "モデルの準備完了：") + download
		}) {
			a.line(a.tr("该模型下载已在进行中。", "This model is already downloading.", "このモデルはダウンロード中です。"))
			continue
		}
		if a.interactive {
			if a.editor != nil {
				a.editor.PaintBottom()
			}
			return "", false
		}
		if err := a.waitForBackground(jobID); err != nil {
			a.problem(err)
			continue
		}
		if action == 0 {
			if err := a.selectModel(c.id); err != nil {
				a.problem(err)
				continue
			}
		}
		return c.id, action == 0
	}
	return "", false
}

func (a *app) selectModel(model string) error {
	if err := a.saveSelectedModel(model); err != nil {
		return err
	}
	a.showModel()
	return nil
}

func (a *app) saveSelectedModel(model string) error {
	if a.cfg.Provider == chat.NPUProvider && model != a.cfg.Model {
		return errors.New("configure npu.model_dir and restart Hoshi to choose another Intel NPU model")
	}
	next := a.session
	next.Model = model
	if err := a.history.State(&next); err != nil {
		return err
	}
	a.session = next
	return a.history.SaveModel(model)
}

// useOpenAIEndpoint starts a provider-scoped session so history from another service
// is kept with its original provider. Persist the connection before changing state.
func (a *app) useOpenAIEndpoint(endpoint, model string) error {
	cfg, err := a.cfg.WithOpenAIEndpoint(endpoint)
	if err != nil {
		return err
	}
	if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
		p.Provider, p.Endpoint = "openai", cfg.Endpoint
		return nil
	}); err != nil {
		return err
	}
	a.cfg = cfg
	a.backend = chat.NewOpenAIWithReadTimeout(cfg.Endpoint, cfg.Stream, cfg.ResponseTimeout)
	a.history = store.Store{Root: cfg.ConversationDir, Enabled: cfg.History, SaveImages: cfg.SaveImages}
	a.session = a.history.New(a.tr("未命名", "Untitled", "無題"), model)
	return nil
}

// providerModelChoices keeps discovery bounded even with several configured services.
func (a *app) providerModelChoices(ctx context.Context) []modelChoice {
	providers := chat.AvailableProviders()
	results := make([][]modelChoice, len(providers))
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var pending sync.WaitGroup
	for i, provider := range providers {
		if a.cfg.Provider == "openai" && provider.Endpoint == a.cfg.Endpoint {
			continue
		}
		pending.Add(1)
		go func(i int, provider chat.Provider) {
			defer pending.Done()
			b := chat.NewOpenAIWithReadTimeout(provider.Endpoint, a.cfg.Stream, a.cfg.ResponseTimeout)
			ids, err := b.ListModels(ctx)
			label := provider.Name
			if err != nil || len(ids) == 0 {
				ids = []string{provider.Model}
				label += a.tr(" · 列表不可用，建议 ID", " · index unavailable, suggested ID", " · 一覧取得不可・推奨 ID")
			}
			sort.Strings(ids)
			seen := make(map[string]bool)
			for _, id := range ids {
				if !seen[id] {
					results[i] = append(results[i], modelChoice{id: id, label: label, ready: true, endpoint: provider.Endpoint})
					seen[id] = true
				}
			}
		}(i, provider)
	}
	pending.Wait()
	var choices []modelChoice
	for _, result := range results {
		choices = append(choices, result...)
	}
	return choices
}

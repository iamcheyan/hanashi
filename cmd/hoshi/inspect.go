package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/iamcheyan/hoshi/internal/chat"
)

type infoRow struct{ label, value string }

func (a *app) info(title string, rows ...infoRow) {
	labelWidth := 0
	for _, row := range rows {
		labelWidth = max(labelWidth, ansi.StringWidth(row.label))
	}
	width := 0
	if a.replySize != nil {
		width, _ = a.replySize()
	}
	a.accent(clean(title))
	for _, row := range rows {
		value := strings.ReplaceAll(strings.ReplaceAll(clean(row.value), "\n", " "), "\t", " ")
		prefix := "  " + row.label + strings.Repeat(" ", labelWidth-ansi.StringWidth(row.label)+2)
		indent := labelWidth + 4
		if width > 0 && width-indent < 18 {
			a.line("  " + row.label)
			prefix, indent = "    ", 4
		}
		if width > indent {
			wrapped := ansi.Wrap(value, width-indent, "/")
			value = strings.ReplaceAll(wrapped, "\n", "\n"+strings.Repeat(" ", indent))
		}
		a.line(prefix + value)
	}
}

func (a *app) showUsage() {
	usage, total, unknown, unpriced := a.sessionUsage()
	a.info(a.tr("会话累计", "Session tokens", "累計トークン"),
		infoRow{a.tr("输入 / 输出 / 总计", "Input / Output / Total", "入力 / 出力 / 合計"), fmt.Sprintf("%d / %d / %d", usage.InputTokens, usage.OutputTokens, usage.TotalTokens)},
		infoRow{a.tr("缓存读 / 写 / 1h 写入", "Cache read / write / 1h", "キャッシュ読込 / 書込 / 1h"), fmt.Sprintf("%d / %d / %d", usage.CacheReadTokens, usage.CacheWriteTokens, usage.CacheWrite1hTokens)},
		infoRow{a.tr("未知用量", "Unknown usage", "使用量不明"), fmt.Sprint(unknown)},
		infoRow{a.tr("预估费用", "Estimated cost", "推定費用"), fmt.Sprintf(a.tr("≈US$%.8f · %d 次费用未知", "≈US$%.8f · %d unpriced", "≈US$%.8f · 料金不明 %d 件"), total, unpriced)},
	)
}

func (a *app) showConfig() {
	tr := a.tr
	thinking := a.cfg.Thinking
	if thinking == "" {
		thinking = chat.ThinkingAuto
	}
	model := []infoRow{
		{tr("模型", "Model", "モデル"), a.effectiveModel()},
		{tr("供应商", "Provider", "プロバイダー"), a.cfg.Provider},
		{tr("推理", "Thinking", "思考"), string(thinking)},
	}
	switch a.cfg.Provider {
	case "openai":
		model = append(model, infoRow{tr("端点", "Endpoint", "エンドポイント"), a.cfg.Endpoint}, infoRow{tr("响应超时", "Response timeout", "応答タイムアウト"), a.cfg.ResponseTimeout.String()})
	case chat.NPUProvider:
		model = append(model, infoRow{tr("模型目录", "Model directory", "モデルの場所"), a.cfg.NPUModelDir})
	case "bedrock":
		model = append(model, infoRow{"AWS Region", a.cfg.Region}, infoRow{"AWS Profile", a.cfg.Profile})
	}
	a.info(tr("模型设置", "Model settings", "モデル設定"), model...)
	maxOutput := fmt.Sprint(a.cfg.MaxOutput)
	if a.cfg.MaxOutput == 0 {
		maxOutput = tr("由服务决定", "Service default", "サービスの既定値")
	}
	a.info(tr("聊天设置", "Chat settings", "チャット設定"),
		infoRow{tr("输入上限", "Input limit", "入力上限"), fmt.Sprint(a.cfg.MaxInput)},
		infoRow{tr("输出上限", "Output limit", "出力上限"), maxOutput},
		infoRow{tr("回答风格", "Response style", "回答スタイル"), a.styleLabel(a.cfg.Style)},
		infoRow{tr("省 Token 模式", "Token saver", "トークン節約"), a.onOff(a.cfg.Eco)},
		infoRow{tr("工作区工具", "Workspace tools", "作業ツール"), a.onOff(a.toolsEnabled())},
		infoRow{tr("会话记录", "History", "履歴"), a.onOff(a.cfg.History)},
		infoRow{tr("保存图片", "Save images", "画像を保存"), a.onOff(a.cfg.SaveImages)},
		infoRow{tr("界面语言", "Language", "言語"), a.lang},
	)
	a.showIndex()
	a.showSearch()
}

func (a *app) onOff(enabled bool) string {
	if enabled {
		return a.tr("开启", "On", "有効")
	}
	return a.tr("关闭", "Off", "無効")
}

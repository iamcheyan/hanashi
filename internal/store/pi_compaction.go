package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/pimsg"
	pisession "github.com/iamcheyan/hoshi/internal/session"
)

const piCompactReserve = 16384
const piKeepRecent = 20000

func piRecoverableLength(result chat.Result, window, desiredOutput int) bool {
	if result.StopReason != "max_tokens" || result.Usage == nil {
		return false
	}
	usage := result.Usage
	return desiredOutput > 0 && usage.OutputTokens < desiredOutput ||
		window > 0 && usage.OutputTokens == 0 && float64(usage.UncachedInput()+usage.CacheReadTokens) >= 0.99*float64(window)
}

func piMessageTokens(message pimsg.Message) int {
	count := func(text string) int { return len(utf16.Encode([]rune(text))) }
	chars := count(message.Summary)
	if message.Role == pimsg.RoleBashExecution {
		if message.ExcludeFromContext != nil && *message.ExcludeFromContext {
			return 0
		}
		chars += count(message.Command) + count(message.Output)
	}
	for _, block := range message.ContentBlocks() {
		chars += count(block.Text) + count(block.Thinking) + count(block.Name) + count(string(block.Arguments))
		if block.Type == pimsg.BlockImage {
			chars += 4800
		}
	}
	for _, section := range message.Sections {
		if section.Text != nil {
			chars += count(*section.Text)
		}
	}
	if len(message.ToolsAdded) > 0 {
		tools, _ := json.Marshal(message.ToolsAdded)
		chars += count(string(tools))
	}
	return (chars + 3) / 4
}

// piProjectedTokens uses real usage only when it describes the current projection.
func PiProjectedTokens(projected pisession.Projection, branch []pisession.Entry) int {
	invalidated := map[string]bool{}
	for _, entry := range branch {
		if entry.Type == pisession.TypeCompaction || entry.Type == pisession.TypeContextEdit {
			clear(invalidated)
		}
		invalidated[entry.ID] = true
	}
	var trailing int
	for i := len(projected.Entries) - 1; i >= 0; i-- {
		entry := projected.Entries[i]
		for j := len(entry.Messages) - 1; j >= 0; j-- {
			msg := entry.Messages[j]
			if u := msg.Usage; invalidated[entry.Entry.ID] && msg.Role == pimsg.RoleAssistant && u != nil && msg.StopReason != pimsg.StopError && msg.StopReason != pimsg.StopAborted {
				used := u.TotalTokens
				if used == 0 {
					used = u.Input + u.Output + u.CacheRead + u.CacheWrite
				}
				if used > 0 {
					return used + trailing
				}
			}
			trailing += piMessageTokens(msg)
		}
	}
	var estimated int
	if system := pimsg.CurrentSystemMessage(projected.Messages); system != nil {
		estimated = piMessageTokens(*system)
	}
	for _, message := range projected.Messages {
		if message.Role != pimsg.RoleSystem {
			estimated += piMessageTokens(message)
		}
	}
	return estimated
}

func piStartsTurn(role string) bool {
	switch role {
	case pimsg.RoleUser, pimsg.RoleBashExecution, pimsg.RoleCustom, pimsg.RoleBranchSummary, pimsg.RoleCompactionSummary:
		return true
	}
	return false
}

// piCompactionCut follows the projected cut points in Pi. Only entries
// that can stand at the start of a retained range are candidates.
func piCompactionCut(entries []pisession.ProjectedEntry, start, budget int) (cut, turnStart int) {
	var candidates []int
	for i := start; i < len(entries); i++ {
		if entries[i].Entry.Type == pisession.TypeCompaction {
			continue
		}
		for _, msg := range entries[i].Messages {
			if piStartsTurn(msg.Role) || msg.Role == pimsg.RoleAssistant {
				candidates = append(candidates, i)
				break
			}
		}
	}
	if len(candidates) == 0 {
		return start, -1
	}
	cut = candidates[0]
	var recent int
	for i := len(entries) - 1; i >= start; i-- {
		for _, msg := range entries[i].Messages {
			recent += piMessageTokens(msg)
		}
		if recent >= budget {
			cut = candidates[len(candidates)-1]
			for _, candidate := range candidates {
				if candidate >= i {
					cut = candidate
					break
				}
			}
			break
		}
	}
	for cut > start && entries[cut-1].Entry.Type != pisession.TypeCompaction && len(entries[cut-1].Messages) == 0 {
		cut--
	}
	for i := cut; i >= start; i-- {
		if entries[i].Entry.Type == pisession.TypeCompaction {
			continue
		}
		for _, msg := range entries[i].Messages {
			if piStartsTurn(msg.Role) {
				if i == cut {
					return cut, -1
				}
				return cut, i
			}
		}
	}
	return cut, -1
}

func omitPiAttempt(manager *pisession.Manager, assistantID string, calls []chat.ToolCall) error {
	if assistantID == "" {
		return errors.New("cannot omit a recovery attempt without a persisted assistant message")
	}
	ids := []string{assistantID}
	callIDs := make(map[string]bool, len(calls))
	for _, call := range calls {
		callIDs[call.ID] = true
	}
	seenAssistant := false
entries:
	for _, entry := range manager.Project().Entries {
		if entry.Entry.ID == assistantID {
			seenAssistant = true
			continue
		}
		if !seenAssistant {
			continue
		}
		for _, message := range entry.Messages {
			if message.Role == pimsg.RoleAssistant {
				break entries
			}
			if message.Role == pimsg.RoleToolResult && callIDs[message.ToolCallID] {
				ids = append(ids, entry.Entry.ID)
				break
			}
		}
	}
	for _, id := range ids {
		if _, err := manager.AppendContextEdit(id, nil); err != nil {
			return err
		}
	}
	return nil
}

// PiConversation handles the active context for a writable Pi session.
type PiConversation struct {
	Session  *pisession.Manager
	Backend  chat.Backend
	Window   int
	Settings PiRunSettings
}

// Bind persists messages and supplies the latest projection for each request.
func (p PiConversation) Bind(req *chat.Request) {
	req.Retry = p.Settings.RetryPolicy()
	req.Context = p.Session.Project().Messages
	req.ProjectContext = func() []pimsg.Message { return p.Session.Project().Messages }
	var assistantID string
	req.OnMessage = func(message pimsg.Message) error {
		id, err := p.Session.AppendMessage(message)
		if err == nil && message.Role == pimsg.RoleAssistant {
			assistantID = id
		}
		return err
	}
	req.OnRetry = func(int, int, time.Duration) error {
		return omitPiAttempt(p.Session, assistantID, nil)
	}
	req.RecoverContext = func(ctx context.Context, result chat.Result, desiredOutput int) (bool, error) {
		if p.Settings.Compaction.Enabled != nil && !*p.Settings.Compaction.Enabled {
			return false, nil
		}
		if !chat.IsContextOverflow(result) && !piRecoverableLength(result, p.Window, desiredOutput) {
			return false, nil
		}
		if err := omitPiAttempt(p.Session, assistantID, result.ToolCalls); err != nil {
			return false, err
		}
		return p.Compact(ctx, *req)
	}
}

// CompactIfNeeded checks the active projection against the model's context budget.
func (p PiConversation) CompactIfNeeded(ctx context.Context, req chat.Request) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if p.Window <= 0 || p.Settings.Compaction.Enabled != nil && !*p.Settings.Compaction.Enabled {
		return false, nil
	}
	branch := p.Session.ActiveBranch()
	reserve, _ := p.Settings.compactionTokens(req.Provider, req.Model)
	if PiProjectedTokens(p.Session.Project(), branch) <= max(0, p.Window-reserve) {
		return false, nil
	}
	return p.Compact(ctx, req)
}

// Compact summarizes older entries and appends a Pi compaction boundary.
func (p PiConversation) Compact(ctx context.Context, source chat.Request) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	manager := p.Session
	branch := manager.ActiveBranch()
	if len(branch) == 0 || branch[len(branch)-1].Type == pisession.TypeCompaction {
		return false, nil
	}
	projected := manager.Project()
	start := 0
	var previous string
	if len(projected.Entries) > 0 && projected.Entries[0].Entry.Type == pisession.TypeCompaction {
		previous = projected.Entries[0].Entry.Summary
		start++
	}
	_, recent := p.Settings.compactionTokens(source.Provider, source.Model)
	cut, turnStart := piCompactionCut(projected.Entries, start, recent)
	if cut <= start || cut >= len(projected.Entries) {
		return false, nil
	}
	historyEnd := cut
	if turnStart >= 0 {
		historyEnd = turnStart
	}
	history := piCompactTranscript(projected.Entries[start:historyEnd])
	var prefix string
	if turnStart >= 0 {
		prefix = piCompactTranscript(projected.Entries[turnStart:cut])
	}
	if history == "" && prefix == "" {
		return false, nil
	}
	var usage *pimsg.Usage
	summarize := func(prompt string) (string, error) {
		request := chat.Request{
			Model: source.Model, Provider: source.Provider, API: source.API, Thinking: source.Thinking,
			System: "You are a context summarization assistant. Only output the requested checkpoint. Do not continue the conversation.",
			Retry:  chat.DefaultRetryPolicy(), Text: prompt,
		}
		result := p.Backend.Send(ctx, request, nil)
		if result.Err != nil {
			return "", result.Err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		summary := strings.TrimSpace(result.Text)
		if summary == "" || result.StopReason == "max_tokens" || result.StopReason == "interrupted" || result.StopReason == "error" || len(result.ToolCalls) > 0 {
			return "", errors.New("compaction did not produce a complete summary")
		}
		if u := result.Usage; u != nil {
			if usage == nil {
				usage = &pimsg.Usage{}
			}
			usage.Input += u.UncachedInput()
			usage.Output += u.OutputTokens
			usage.CacheRead += u.CacheReadTokens
			usage.CacheWrite += u.CacheWriteTokens
			usage.CacheWrite1h += u.CacheWrite1hTokens
			usage.TotalTokens += u.TotalTokens
		}
		return summary, nil
	}
	summary := previous
	if history != "" {
		prompt := "<conversation>\n" + history + "\n</conversation>\n\n"
		if previous != "" {
			prompt += "<previous-summary>\n" + previous + "\n</previous-summary>\n\nPreserve prior context and update it with the new information. "
		}
		var err error
		summary, err = summarize(prompt + "Use sections for Goal, Constraints & Preferences, Progress, Key Decisions, Next Steps, and Critical Context. Preserve exact paths, identifiers, and errors.")
		if err != nil {
			return false, err
		}
	}
	if prefix != "" {
		turn, err := summarize("# Conversation\n" + prefix + "\n\n# Instructions\nSummarize the beginning of the current turn under Original Request, Progress So Far, and Context Needed to Continue. Use only information explicitly present above.")
		if err != nil {
			return false, err
		}
		if summary == "" {
			summary = "No prior history."
		}
		summary += "\n\n---\n\n**Turn Context (split turn):**\n\n" + turn
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	_, err := manager.AppendCompaction(summary, projected.Entries[cut].Entry.ID, PiProjectedTokens(projected, branch), nil, usage, false)
	return err == nil, err
}

func piCompactTranscript(entries []pisession.ProjectedEntry) string {
	var parts []string
	for _, entry := range entries {
		if entry.Entry.Type == pisession.TypeCompaction {
			continue
		}
		for _, msg := range entry.Messages {
			text := msg.Text()
			switch msg.Role {
			case pimsg.RoleUser, pimsg.RoleCustom, pimsg.RoleBranchSummary:
				if text != "" {
					parts = append(parts, "[User]: "+text)
				}
			case pimsg.RoleBashExecution:
				if msg.ExcludeFromContext == nil || !*msg.ExcludeFromContext {
					parts = append(parts, "[User]: Ran "+msg.Command+"\n"+text)
				}
			case pimsg.RoleAssistant:
				if text != "" {
					parts = append(parts, "[Assistant]: "+text)
				}
				var calls []string
				for _, call := range msg.ToolCalls() {
					calls = append(calls, call.Name+"("+string(call.Arguments)+")")
				}
				if len(calls) > 0 {
					parts = append(parts, "[Assistant tool calls]: "+strings.Join(calls, "; "))
				}
			case pimsg.RoleToolResult:
				if chars := utf16.Encode([]rune(text)); len(chars) > 2000 {
					end := 2000
					if chars[end-1] >= 0xd800 && chars[end-1] <= 0xdbff {
						end--
					}
					text = string(utf16.Decode(chars[:end])) + fmt.Sprintf("\n\n[... %d more characters truncated]", len(chars)-2000)
				}
				if text != "" {
					parts = append(parts, "[Tool result]: "+text)
				}
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/iamcheyan/hoshi/internal/pimsg"
	pisession "github.com/iamcheyan/hoshi/internal/session"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

func hoshiSessionDir(explicit string, settings ...*string) string {
	cwd, _ := os.Getwd()
	var override string
	if len(settings) > 0 && settings[0] != nil {
		override = pisession.ResolveConfiguredDir(cwd, explicit, *settings[0])
	} else {
		override = pisession.ResolveOverride(cwd, explicit, "")
	}
	if override != "" {
		return override
	}
	return pisession.DefaultDir(cwd, "")
}

func piProviderAPI(provider string) string {
	switch provider {
	case "anthropic":
		return "anthropic-messages"
	case "bedrock":
		return "bedrock-converse-stream"
	default:
		return "openai-completions"
	}
}

func piProviderForSettings(cfg store.Settings) string {
	if cfg.PiProvider != "" { return cfg.PiProvider }
	return cfg.Provider
}

func (a *app) preparePiSession() error {
	if a.session.InitError != nil {
		return a.session.InitError
	}
	if a.session.ExternalPi {
		fork, err := a.history.Fork(a.session, a.session.Name+" (fork from Pi)", a.session.Model)
		if err != nil {
			return err
		}
		a.session = fork
	}
	if a.session.Pi == nil {
		return os.ErrInvalid
	}
	state := a.session.Pi.ContextState()
	provider := piProviderForSettings(a.cfg)
	if state.Model == nil || state.Model.ModelID != a.session.Model || state.Model.Provider != provider {
		if _, err := a.session.Pi.AppendModelChange(provider, a.session.Model); err != nil {
			return err
		}
	}
	thinking := "off"
	if a.cfg.Thinking == "on" && a.cfg.Style != "chat-only" {
		thinking = "medium"
	}
	if state.ThinkingLevel != thinking {
		if _, err := a.session.Pi.AppendThinkingLevelChange(thinking); err != nil {
			return err
		}
	}
	return a.history.State(&a.session)
}

func openPiRuntime(path string) (store.Session, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return store.Session{}, err
	}
	manager, err := pisession.OpenReadOnly(path)
	if err != nil {
		return store.Session{}, err
	}
	view := store.PiSessionView(manager)
	view.ExternalPi = !store.IsHoshiPiSession(manager)
	return view, nil
}

func (a *app) piTreeCommand(command string, args []string) error {
	manager := a.session.Pi
	if manager == nil || manager.LeafID() == "" {
		return errors.New("session has no entries")
	}
	if len(args) > 1 {
		return errors.New("expected at most one session entry ID")
	}
	id := manager.LeafID()
	if len(args) == 1 {
		id = args[0]
	}
	if command != "/clone" && len(args) == 0 {
		var ids []string
		var choices []terminal.Choice
		for _, entry := range manager.DecodedEntries() {
			label := entry.Type
			var message pimsg.Message
			if entry.Type == pisession.TypeMessage && json.Unmarshal(entry.Message, &message) == nil {
				label = message.Role + " · " + clean(strings.Join(strings.Fields(message.Text()), " "))
			}
			if command == "/fork" && message.Role != pimsg.RoleUser {
				continue
			}
			ids = append(ids, entry.ID)
			choices = append(choices, terminal.Choice{Label: label, Search: entry.ID + " " + label})
		}
		if len(choices) == 0 {
			return errors.New("no matching entries")
		}
		if a.editor == nil {
			return errors.New("supply a session entry ID")
		}
		selected, err := a.editor.SelectItems(command, choices, len(choices)-1)
		if err != nil || selected < 0 {
			return err
		}
		id = ids[selected]
	}
	if command == "/tree" {
		if err := manager.Branch(id); err != nil {
			return err
		}
		view := store.PiSessionView(manager)
		view.ID = a.session.ID
		view.ExternalPi = a.session.ExternalPi
		if view.Model == "" {
			view.Model = a.session.Model
		}
		a.openSession(view)
		return nil
	}
	var draft []terminal.Part
	if command == "/fork" {
		entries := manager.BranchEntriesFrom(id)
		if len(entries) == 0 {
			return errors.New("entry not found")
		}
		var selected pisession.Entry
		var message pimsg.Message
		if json.Unmarshal(entries[len(entries)-1], &selected) != nil || json.Unmarshal(selected.Message, &message) != nil || message.Role != pimsg.RoleUser {
			return errors.New("fork requires a user message entry")
		}
		if selected.ParentID == nil {
			id = ""
		} else {
			id = *selected.ParentID
		}
		draft = []terminal.Part{{Text: message.Text()}}
	}
	view, err := a.history.ForkPiBranch(a.session, id)
	if err != nil {
		return err
	}
	a.openSession(view)
	a.draft = draft
	return nil
}

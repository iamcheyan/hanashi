package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	pisession "github.com/iamcheyan/hoshi/internal/session"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/terminal"
)

type startupOptions struct {
	print, latest, resume, list, noSession     bool
	session, sessionID, sessionDir, name, fork string
	export, system                             string
	appendSystem                               []string
}

func (s *startupOptions) register(flags *flag.FlagSet) {
	flags.BoolVar(&s.print, "print", false, "send startup messages, print replies, and exit")
	flags.BoolVar(&s.latest, "continue", false, "continue the most recent session")
	flags.BoolVar(&s.latest, "c", false, "continue the most recent session (shorthand)")
	flags.BoolVar(&s.resume, "resume", false, "choose a session to resume")
	flags.BoolVar(&s.resume, "r", false, "choose a session to resume (shorthand)")
	flags.StringVar(&s.session, "session", "", "resume a session by path, ID or prefix")
	flags.StringVar(&s.fork, "fork", "", "copy the full session tree from a path, ID or prefix")
	flags.StringVar(&s.sessionID, "session-id", "", "open or start a session with an exact ID, or set the fork ID")
	flags.StringVar(&s.sessionDir, "session-dir", "", "use a dedicated directory for this provider's conversations")
	flags.StringVar(&s.name, "name", "", "set the session display name")
	flags.StringVar(&s.name, "n", "", "set the session display name (shorthand)")
	flags.StringVar(&s.export, "export", "", "export a Hoshi session ID or Pi JSONL file; optionally give an output path")
	flags.BoolVar(&s.list, "list-models", false, "list models, optionally filtered by a positional search term")
	flags.StringVar(&s.system, "system-prompt", "", "replace the base system prompt for this run")
	flags.Func("append-system-prompt", "append text or a text file to the system prompt for this run (repeatable)", func(text string) error {
		s.appendSystem = append(s.appendSystem, text)
		return nil
	})
}

// Split options and positionals while respecting flag values and the -- delimiter.
// The old -p TEXT spelling still takes precedence over using -p as a switch.
func parseStartupFlags(flags *flag.FlagSet, args []string) ([]string, error) {
	var options, positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positionals = append(positionals, arg)
			continue
		}
		if (arg == "-p" || arg == "--p") && (i+1 == len(args) || args[i+1] == "--") {
			options = append(options, "--print")
			continue
		}
		options = append(options, arg)
		name, _, assigned := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		f := flags.Lookup(name)
		if f == nil || assigned {
			continue
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}
	return positionals, flags.Parse(options)
}

func (s startupOptions) selectSession(a *app, model string, overrideModel bool) (bool, error) {
	if s.noSession {
		if s.sessionID != "" {
			manager, err := a.history.NewPiSessionWithID(s.sessionID)
			if err != nil {
				return false, err
			}
			a.session.Pi, a.session.ID, a.session.InitError = manager, manager.ID(), nil
		}
		return true, nil
	}
	id := s.session
	if s.latest && a.history.PiDir == "" {
		sessions, err := a.history.List("")
		if err != nil {
			return false, err
		}
		if len(sessions) > 0 {
			id = sessions[0].ID
		}
	}
	if s.sessionID != "" {
		id = s.sessionID
	}
	if s.fork != "" {
		id = s.fork
	}
	var selected store.Session
	if s.resume {
		var ok bool
		selected, ok = a.chooseSession(a.tr("恢复会话", "Resume Session", "会話を再開"), "")
		if !ok {
			return false, nil
		}
	} else if s.latest && a.history.PiDir != "" {
		local, _ := s.piSessionLists(a)
		if len(local) == 0 {
			return true, nil
		}
		var err error
		selected, err = store.OpenPiPath(local[0].Path)
		if err != nil {
			return false, err
		}
	} else if id != "" {
		var err error
		var foreign bool
		if a.history.PiDir != "" && s.sessionID != "" && s.fork == "" {
			var cwd string
			cwd, err = os.Getwd()
			if err == nil {
				if path := pisession.FindByID(a.history.PiDir, id, cwd); path != "" {
					selected, err = store.OpenPiPath(path)
				} else {
					err = os.ErrNotExist
				}
			}
		} else if a.history.PiDir != "" && (strings.ContainsAny(id, "/\\") || strings.HasSuffix(id, ".jsonl")) {
			var path string
			path, err = filepath.Abs(expandPath(id))
			if err == nil {
				if s.fork != "" {
					selected, err = openPiRuntime(path)
				} else {
					selected, err = a.history.OpenPiTarget(path)
				}
			}
		} else if a.history.PiDir != "" {
			info, global := s.findPiSession(a, id)
			foreign = global
			if info.Path == "" {
				err = fmt.Errorf("no session found matching %q: %w", id, os.ErrNotExist)
			} else if s.fork != "" || foreign {
				selected, err = openPiRuntime(info.Path)
			} else {
				selected, err = store.OpenPiPath(info.Path)
			}
		} else {
			selected, err = a.history.Load(id)
		}
		if errors.Is(err, os.ErrNotExist) && s.sessionID != "" && s.fork == "" {
			if a.history.PiDir != "" {
				manager, createErr := a.history.NewPiSessionWithID(id)
				if createErr != nil {
					return false, createErr
				}
				a.session.Pi = manager
			}
			a.session.ID = id
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if foreign && s.fork == "" {
			if !a.interactive || a.editor == nil {
				return false, fmt.Errorf("session %q belongs to %s; use --fork to continue in this project", id, selected.Cwd)
			}
			a.line(a.tr("会话来自其他项目", "Session found in a different project", "別のプロジェクトの会話") + " · " + selected.Cwd)
			if !a.confirm(a.tr("将会话分叉到当前目录？", "Fork this session into the current directory?", "現在のディレクトリに分岐しますか？"), "Fork") {
				return false, nil
			}
			selected, err = a.history.ForkPiTree(selected, "", selected.Model, "")
			if err != nil {
				return false, err
			}
		}
	} else {
		return true, nil
	}
	if overrideModel || selected.Model == "" {
		selected.Model = model
	}
	a.restoreSession(selected)
	return true, nil
}

// piSessionLists includes Hoshi's active store and the default Pi store.
// A custom directory limits global lookup to that shared directory.
func (s startupOptions) piSessionLists(a *app) (local, global []pisession.Info) {
	cwd := a.cwd()
	global = pisession.ListSessions(a.history.PiDir)
	if pisession.ResolveOverride(cwd, s.sessionDir, "") == "" {
		global = append(global, pisession.ListAllSessions(filepath.Dir(a.history.PiDir))...)
		global = append(global, pisession.ListAllSessions(pisession.SessionsRoot(""))...)
	}
	slices.SortStableFunc(global, func(left, right pisession.Info) int { return right.Modified.Compare(left.Modified) })
	seen := make(map[string]bool)
	global = slices.DeleteFunc(global, func(info pisession.Info) bool {
		path := canonicalProjectPath(info.Path)
		duplicate := seen[path]
		seen[path] = true
		return duplicate
	})
	for _, info := range global {
		if info.CWD != "" && canonicalProjectPath(info.CWD) == cwd {
			local = append(local, info)
		}
	}
	return local, global
}

func (s startupOptions) findPiSession(a *app, id string) (pisession.Info, bool) {
	local, global := s.piSessionLists(a)
	for i, list := range [][]pisession.Info{local, global} {
		for _, info := range list {
			if info.ID == id {
				return info, i != 0
			}
		}
		for _, info := range list {
			if strings.HasPrefix(info.ID, id) {
				return info, i != 0
			}
		}
	}
	return pisession.Info{}, false
}

func startupInput(a *app, in *os.File, prompt, stdin string, args []string) ([][]terminal.Part, error) {
	var inputs [][]terminal.Part
	var attachments []terminal.Part
	var attachmentBytes, imageBytes, imageCount int
	for _, arg := range args {
		if path, ok := strings.CutPrefix(arg, "@"); ok && path != "" {
			part, err := a.readFile(expandPath(path))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			if part.File != nil {
				attachmentBytes += len(part.File.Text)
				if attachmentBytes > 16<<20 {
					return nil, errors.New("attached text exceeds 16 MiB")
				}
			}
			if part.Image != nil {
				imageCount++
				imageBytes += len(part.Image.Data)
				if imageCount > 20 || imageBytes > 15_000_000 {
					return nil, errors.New("attach at most 20 images and 15 MB total")
				}
			}
			attachments = append(attachments, part)
		} else if strings.TrimSpace(arg) != "" {
			if _, err := readOneShot(nil, arg, ""); err != nil {
				return nil, err
			}
			inputs = append(inputs, []terminal.Part{{Text: arg}})
		}
	}
	message, err := readOneShot(in, prompt, stdin)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(message) != "" {
		inputs = append([][]terminal.Part{{{Text: message}}}, inputs...)
	}
	if len(attachments) != 0 {
		if len(inputs) == 0 {
			inputs = append(inputs, attachments)
		} else {
			inputs[0] = append(inputs[0], attachments...)
		}
	}
	return inputs, nil
}

func (a *app) listStartupModels(search string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	choices, err := a.modelChoices(ctx)
	if err != nil {
		return err
	}
	for _, choice := range choices {
		if !strings.Contains(strings.ToLower(choice.id+" "+choice.label), strings.ToLower(search)) {
			continue
		}
		if choice.label == "" {
			a.line(choice.id)
		} else {
			a.line(choice.id + "\t" + choice.label)
		}
	}
	return nil
}

func startupExport(history store.Store, source string, args []string, out io.Writer) error {
	var session store.Session
	var err error
	if strings.EqualFold(filepath.Ext(source), ".jsonl") {
		session, err = openPiRuntime(expandPath(source))
	} else {
		session, err = history.Load(source)
	}
	if err != nil {
		return err
	}
	a := app{history: history, session: session}
	path, err := a.exportSession(args)
	if err == nil {
		fmt.Fprintln(out, clean(path))
	}
	return err
}

func (s startupOptions) selectsSession() bool {
	return s.latest || s.resume || s.session != "" || s.sessionID != "" || s.fork != ""
}

func (s startupOptions) validate(args []string, prompt, stdin string, otherAction bool) error {
	modes := 0
	for _, set := range []bool{s.latest, s.resume, s.session != "", s.sessionID != "" || s.fork != ""} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("choose one of --continue, --resume, --session, --session-id or --fork")
	}
	if s.sessionID != "" && !pisession.ValidSessionID(s.sessionID) {
		return errors.New("--session-id must contain only letters, digits, dots, underscores or hyphens and start and end with a letter or digit")
	}
	if s.list || s.export != "" || otherAction {
		if modes > 0 || s.name != "" || s.print || prompt != "" || stdin != "" ||
			s.list && s.export != "" || otherAction && (s.list || s.export != "" || len(args) != 0) ||
			s.export != "" && len(args) > 1 {
			return errors.New("use --list-models, --export and other utility commands separately from chat startup options")
		}
	}
	return nil
}

func startupHistoryDir(path string) (string, error) {
	path, err := filepath.Abs(expandPath(path))
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("--session-dir requires a directory")
	}
	return path, nil
}

// Like Pi, an existing path is read as a file. Other values are literal text.
func startupSystemText(value string) (string, error) {
	path := expandPath(value)
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrPermission) {
		return value, nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("--append-system-prompt requires text or a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if len(data) > limit || !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
		return "", errors.New("--append-system-prompt file must be UTF-8 text of at most 16 MiB")
	}
	return string(data), nil
}

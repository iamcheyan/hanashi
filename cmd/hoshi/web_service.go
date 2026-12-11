package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/chat"
	"github.com/iamcheyan/hoshi/internal/store"
	"github.com/iamcheyan/hoshi/internal/webchat"
)

func startWebService(cfg store.Settings, history store.Store, backend chat.Backend, model, lang string, addr string) (*http.Server, net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !strings.EqualFold(host, "localhost") && (net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback()) {
		return nil, nil, errors.New("web chat must bind to localhost or a loopback IP address")
	}
	pluginPath, err := pluginManager().PackagePath("web-chat")
	if err != nil {
		return nil, nil, fmt.Errorf("web chat plugin is not installed and enabled; install it with `hoshi plugins install web-chat`, then enable it with `hoshi plugins enable web-chat`: %w", err)
	}
	localModel := chat.NewOpenAIWithReadTimeout("http://localhost:11434/v1/chat/completions", cfg.Stream, cfg.ResponseTimeout)
	voice := webchat.NewLocalVoice()
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	piRoot := piProjectRoot(home, cwd)
	prefs := store.Store{Root: cfg.StateDir, Enabled: history.Enabled}
	server := &http.Server{Addr: addr, Handler: (&webchat.Server{PagePath: filepath.Join(pluginPath, "page.html"), ASR: voice, TTS: voice, History: history, Backend: backend, LocalModelBackend: localModel, ListLocalModels: localModel.ListModels, ListPiSessions: func() []store.Session { return listPiSessions(piRoot) }, LoadPiSession: func(id string) (store.Session, error) { return loadPiSession(piRoot, id) }, UpdatePiSessions: func(enabled bool) error {
		return prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error { p.WebPiSessions = &enabled; return nil })
	}, PiSessionsSetting: func() (bool, error) {
		p, err := prefs.RuntimePreferences()
		if err != nil {
			return false, err
		}
		if p.WebPiSessions != nil {
			return *p.WebPiSessions, nil
		}
		return cfg.WebPiSessions, nil
	}, PiSessionsEnabled: cfg.WebPiSessions, WebAddress: addr, WebEnabled: cfg.WebEnabled, Model: model, Language: lang, System: appendSystemInstruction(cfg.System, styleInstruction(cfg.Style)), Thinking: cfg.Thinking, MaxOutput: cfg.MaxOutput, MaxEdge: cfg.MaxEdge, MaxBytes: cfg.MaxBytes}).Handler(), ReadHeaderTimeout: 5 * time.Second}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	return server, listener, nil
}

func runWebServiceUntil(ctx context.Context, server *http.Server, listener net.Listener) error {
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func webServiceDetails(addr string) string { return fmt.Sprintf("http://%s/", addr) }

func webServiceStatePath(cfg store.Settings) string {
	return filepath.Join(cfg.StateDir, "web-service.json")
}

type webServiceState struct {
	PID     int    `json:"pid"`
	Address string `json:"address"`
}

func saveWebServiceState(cfg store.Settings, state webServiceState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return err
	}
	return os.WriteFile(webServiceStatePath(cfg), append(data, '\n'), 0600)
}

func readWebServiceState(cfg store.Settings) (webServiceState, error) {
	data, err := os.ReadFile(webServiceStatePath(cfg))
	if err != nil {
		return webServiceState{}, err
	}
	var state webServiceState
	err = json.Unmarshal(data, &state)
	return state, err
}

func webServiceRunning(cfg store.Settings) bool {
	state, err := readWebServiceState(cfg)
	if err != nil || state.PID < 1 {
		return false
	}
	return isOwnedWebService(state)
}

func webServiceExecutable() string {
	executable, err := os.Executable()
	if err != nil {
		return "hoshi"
	}
	return executable
}

func startDetachedWebService(cfg store.Settings, history store.Store, backend chat.Backend, model, lang string) error {
	if !cfg.History {
		return errors.New("web service requires conversation history")
	}
	if strings.TrimSpace(model) == "" {
		return errors.New("web service requires a configured model")
	}
	if webServiceRunning(cfg) {
		return nil
	}
	cmd := exec.Command(webServiceExecutable(), "--web", "--web-addr", cfg.WebAddr)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	return saveWebServiceState(cfg, webServiceState{PID: cmd.Process.Pid, Address: cfg.WebAddr})
}

func stopDetachedWebService(cfg store.Settings) error {
	state, err := readWebServiceState(cfg)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !isOwnedWebService(state) {
		return errors.New("cannot verify web service process identity; refusing to signal PID")
	}
	process, err := os.FindProcess(state.PID)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		err = process.Kill()
	} else {
		err = process.Signal(os.Interrupt)
	}
	if err != nil {
		return err
	}
	_ = os.Remove(webServiceStatePath(cfg))
	return nil
}

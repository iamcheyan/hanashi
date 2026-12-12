package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHarnessConfig(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, tc := range []struct {
		name, config, override, want string
	}{
		{"default", "", "", HarnessReadOnly},
		{"chat", "[chat]\nharness = 'chat'", "", HarnessChat},
		{"readonly", "[chat]\nharness = 'readonly'", "", HarnessReadOnly},
		{"full", "[chat]\nharness = 'full'", "", HarnessFull},
		{"override", "[chat]\nharness = 'full'", HarnessChat, HarnessChat},
		{"invalid", "[chat]\nharness = 'secret-value'", "", ""},
		{"wrong-type", "[chat]\nharness = true", "", ""},
		{"empty", "[chat]\nharness = ''", "", ""},
		{"invalid-override", "", "secret-value", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestFile(t, path, tc.config)
			got, err := Load(Options{ConfigPath: path, Harness: tc.override})
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "chat.harness") || strings.Contains(err.Error(), "secret-value") {
					t.Fatalf("expected safe harness validation error, got %v", err)
				}
			} else if err != nil || got.Harness != tc.want {
				t.Fatalf("harness = %q, want %q: %v", got.Harness, tc.want, err)
			}
		})
	}
}

func TestHarnessPreferencesPrecedence(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, "[chat]\nharness = 'chat'\n")
	initial, err := Load(Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	st := Store{Root: initial.StateDir, Enabled: true}
	for _, mode := range []string{HarnessChat, HarnessReadOnly, HarnessFull} {
		if err := st.UpdateRuntimePreferences(func(p *RuntimePreferences) error {
			p.Harness = mode
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		got, err := Load(Options{ConfigPath: path})
		if err != nil || got.Harness != mode {
			t.Fatalf("saved harness = %q, want %q: %v", got.Harness, mode, err)
		}
	}
	got, err := Load(Options{ConfigPath: path, Harness: HarnessReadOnly})
	if err != nil || got.Harness != HarnessReadOnly {
		t.Fatalf("explicit harness = %q: %v", got.Harness, err)
	}
	got, err = Load(Options{ConfigPath: path, NoHistory: true})
	if err != nil || got.Harness != HarnessChat {
		t.Fatalf("no-history harness = %q: %v", got.Harness, err)
	}
	if err := st.UpdateRuntimePreferences(func(p *RuntimePreferences) error {
		p.Harness = "invalid"
		return nil
	}); err == nil {
		t.Fatal("persisted invalid harness")
	}
	prefs, err := st.RuntimePreferences()
	if err != nil || prefs.Harness != HarnessFull {
		t.Fatalf("invalid update changed preferences: %+v, %v", prefs, err)
	}
	writeTestFile(t, filepath.Join(st.Root, preferencesName), `{"harness":"invalid"}`)
	if _, err := st.RuntimePreferences(); err == nil {
		t.Fatal("loaded invalid harness preference")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "[chat]\nharness = 'chat'\n" {
		t.Fatalf("configuration was rewritten: %q, %v", data, err)
	}
}

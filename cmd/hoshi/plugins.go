package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/iamcheyan/hoshi/internal/plugins"
	"github.com/iamcheyan/hoshi/internal/store"
)

func pluginManager() *plugins.Manager {
	root := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(root) {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, ".local", "state")
	}
	return plugins.NewManager(filepath.Join(root, "hoshi", "plugins"))
}

func pluginDisplayName(item plugins.Installed) string {
	if item.ID == "vim-browser" {
		return "阅读模式"
	}
	return item.Name
}

func pluginIsInstalled(id string) bool {
	items, err := pluginManager().List()
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.ID == id {
			return item.Version != ""
		}
	}
	return false
}

// Missing plugins override legacy enable preferences without downloading anything.
func applyPluginAvailability(cfg *store.Settings) {
	manager := pluginManager()
	if _, err := manager.PackagePath("web-chat"); err != nil {
		cfg.WebEnabled = false
	}
	if _, err := manager.PackagePath("vim-browser"); err != nil {
		cfg.VimMode = false
	}
	if cfg.Index.Endpoint == "" {
		if _, err := manager.PackagePath("xerj"); err != nil {
			cfg.Index.Enabled = false
		}
	}
}

func runPlugins(args []string, out, stderr io.Writer) int {
	if len(args) == 0 {
		args = []string{"list"}
	}
	manager := pluginManager()
	switch args[0] {
	case "list":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "Usage: hoshi plugins list")
			return 2
		}
		items, err := manager.List()
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		for _, item := range items {
			state := "not installed"
			if item.Version != "" {
				state = "disabled"
				if item.Enabled {
					state = "enabled"
				}
			}
			fmt.Fprintf(out, "%-14s %-12s %s\n", item.ID, state, pluginDisplayName(item))
		}
		return 0
	case "install":
		flags := flag.NewFlagSet("hoshi plugins install", flag.ContinueOnError)
		flags.SetOutput(stderr)
		file := flags.String("file", "", "install an offline plugin archive from this path")
		tag := flags.String("tag", "", "GitHub release tag (defaults to the catalog release)")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		if flags.NArg() != 1 {
			fmt.Fprintln(stderr, "Usage: hoshi plugins install [--tag vX.Y.Z] [--file archive.zip] <id>")
			return 2
		}
		id := flags.Arg(0)
		releaseTag := *tag
		if releaseTag == "" {
			for _, d := range plugins.Catalog() {
				if d.ID == id {
					releaseTag = d.ReleaseTag
				}
			}
		}
		known := false
		for _, d := range plugins.Catalog() {
			if d.ID == id {
				known = true
				break
			}
		}
		if !known {
			fmt.Fprintln(stderr, "unknown plugin ID")
			return 2
		}
		var err error
		if *file != "" {
			data, e := os.ReadFile(*file)
			if e != nil {
				fmt.Fprintln(stderr, clean(e.Error()))
				return 1
			}
			err = manager.InstallArchive(id, filepath.Base(*file), data)
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			err = manager.InstallFromURL(ctx, id, releaseTag, "", "")
		}
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		fmt.Fprintf(out, "Installed %s (disabled). Review and explicitly enable it with `hoshi plugins enable %s`.\n", id, id)
		return 0
	case "enable", "disable", "remove":
		if len(args) != 2 {
			fmt.Fprintf(stderr, "Usage: hoshi plugins %s <id>\n", args[0])
			return 2
		}
		id := strings.TrimSpace(args[1])
		items, err := manager.List()
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		previous := false
		for _, item := range items {
			if item.ID == id {
				previous = item.Enabled
				break
			}
		}
		switch args[0] {
		case "enable":
			err = manager.SetEnabled(id, true)
		case "disable":
			err = manager.SetEnabled(id, false)
		case "remove":
			err = manager.Remove(id)
		}
		if err != nil {
			fmt.Fprintln(stderr, clean(err.Error()))
			return 1
		}
		cfg, loadErr := store.Load(store.Options{})
		if loadErr != nil {
			if args[0] == "remove" {
				fmt.Fprintf(stderr, "Plugin %s was removed, but preferences could not be updated: %s\n", id, clean(loadErr.Error()))
				return 1
			}
			if args[0] != "remove" {
				if rollback := manager.SetEnabled(id, previous); rollback != nil {
					fmt.Fprintf(stderr, "plugin configuration failed: %s; rollback failed: %s\n", clean(loadErr.Error()), clean(rollback.Error()))
					return 1
				}
			}
			fmt.Fprintln(stderr, clean(loadErr.Error()))
			return 1
		}
		{
			enabled := args[0] == "enable"
			prefs := store.Store{Root: cfg.StateDir, Enabled: true}
			if err := prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
				switch id {
				case "web-chat":
					p.WebEnabled = &enabled
				case "vim-browser":
					p.VimMode = &enabled
				case "xerj":
					p.IndexEnabled = &enabled
				}
				return nil
			}); err != nil {
				if args[0] == "remove" {
					fmt.Fprintf(stderr, "Plugin %s was removed, but preferences could not be updated: %s\n", id, clean(err.Error()))
					return 1
				}
				if args[0] != "remove" {
					if rollback := manager.SetEnabled(id, previous); rollback != nil {
						fmt.Fprintf(stderr, "plugin preference update failed: %s; rollback failed: %s\n", clean(err.Error()), clean(rollback.Error()))
						return 1
					}
				}
				fmt.Fprintln(stderr, clean(err.Error()))
				return 1
			}
		}
		fmt.Fprintf(out, "Plugin %s %s.\n", id, args[0])
		return 0
	default:
		fmt.Fprintln(stderr, "Usage: hoshi plugins [list|install|enable|disable|remove]")
		return 2
	}
}

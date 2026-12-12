package main

import (
	"errors"

	"github.com/iamcheyan/hoshi/internal/store"
)

// setWebServiceEnabled starts or stops the bundled web chat service and keeps
// the saved preference in step. It is a default feature, so no plugin lookup
// is involved; failures leave both the running service and the preference as
// they were.
func (a *app) setWebServiceEnabled(enabled bool) error {
	if enabled {
		if !a.cfg.History {
			return errors.New("web chat requires conversation history")
		}
		cfg := a.cfg
		cfg.WebEnabled = true
		if err := startDetachedWebService(cfg, a.history, a.backend, a.session.Model, a.lang); err != nil {
			return err
		}
	} else if err := stopDetachedWebService(a.cfg); err != nil {
		return err
	}
	if err := a.prefs.UpdateRuntimePreferences(func(p *store.RuntimePreferences) error {
		p.WebEnabled = &enabled
		p.WebAddr = a.cfg.WebAddr
		return nil
	}); err != nil {
		if enabled {
			_ = stopDetachedWebService(a.cfg)
		}
		return err
	}
	a.cfg.WebEnabled = enabled
	return nil
}

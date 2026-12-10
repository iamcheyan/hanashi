package store

import (
	"errors"
	"os"
)

// ImportText creates a complete session from turns and publishes it only after
// every record has been written successfully.
func (s Store) ImportText(name, model string, turns []Turn) (Session, error) {
	session := s.New(name, model)
	if err := validateSession(&session); err != nil {
		return Session{}, err
	}
	if len(turns) == 0 {
		return Session{}, errors.New("cannot import an empty session")
	}
	prepared := make([]Turn, len(turns))
	for i, turn := range turns {
		preparedTurn, err := prepareTurn(&session, turn, nil, false)
		if err != nil {
			return Session{}, err
		}
		prepared[i] = preparedTurn
	}
	if !s.Enabled {
		session.Turns = prepared
		return session, nil
	}

	root, err := s.openRoot(true)
	if err != nil {
		return Session{}, err
	}
	defer root.Close()
	stage := ".import-" + session.ID
	if existing, err := childDirectory(root, stage, false); err == nil {
		existing.Close()
		return Session{}, errors.New("generated staging path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return Session{}, err
	}
	dir, err := childDirectory(root, stage, true)
	if err != nil {
		return Session{}, err
	}
	dirOpen := true
	defer func() {
		if dirOpen {
			_ = dir.Close()
		}
		_ = removeTree(root, stage)
	}()
	if err := privateDirectory(dir); err != nil {
		return Session{}, err
	}
	state := diskState{ID: session.ID, Name: session.Name, Model: session.Model, ContextStart: &session.ContextStart}
	state.Created = now()
	if err := writeState(dir, state); err != nil {
		return Session{}, err
	}
	for i, turn := range prepared {
		if err := persistTurn(dir, state, turn, nil, false, i+1); err != nil {
			return Session{}, err
		}
	}
	if err := dir.Close(); err != nil {
		return Session{}, err
	}
	dirOpen = false
	if err := renameChild(root, stage, session.ID); err != nil {
		return Session{}, err
	}
	session.Turns = prepared
	return session, nil
}

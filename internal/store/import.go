package store

import (
	"errors"
	"os"
	"strings"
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

	session.Turns = prepared
	return session, s.publishSession(session, nil)
}

// Fork makes an independent copy of a saved conversation, including saved images.
func (s Store) Fork(source Session, name, model string) (Session, error) {
	if s.PiDir != "" {
		return s.piFork(source, name, model)
	}
	if err := validateSession(&source); err != nil {
		return Session{}, err
	}
	session := s.New(name, model)
	session.ContextStart = source.ContextStart
	session.Turns = source.Turns
	if err := validateSession(&session); err != nil {
		return Session{}, err
	}
	return session, s.publishSession(session, func(root, dest *os.File) error {
		return withSession(root, source.ID, false, false, func(dir *os.File) error {
			return copySessionImages(dir, dest, source.Turns)
		})
	})
}

func copySessionImages(source, dest *os.File, turns []Turn) error {
	var from, to *os.File
	for _, turn := range turns {
		for _, image := range turn.Attachments {
			if image.File == "" {
				continue
			}
			if !attachmentRE.MatchString(image.File) {
				return errors.New("invalid attachment path")
			}
			if from == nil {
				var err error
				from, err = childDirectory(source, "attachments", false)
				if err != nil {
					return err
				}
				defer from.Close()
				to, err = childDirectory(dest, "attachments", true)
				if err != nil {
					return err
				}
				defer to.Close()
				if err := privateDirectory(to); err != nil {
					return err
				}
			}
			name := strings.TrimPrefix(image.File, "attachments/")
			data, err := readSmallFile(from, name, 15_000_000)
			if err != nil {
				return err
			}
			if err := atomicWrite(to, name, data); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s Store) publishSession(session Session, copyImages func(root, dir *os.File) error) error {
	root, err := s.openRoot(true)
	if err != nil {
		return err
	}
	defer root.Close()
	stage := ".import-" + session.ID
	if existing, err := childDirectory(root, stage, false); err == nil {
		existing.Close()
		return errors.New("generated staging path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, err := childDirectory(root, stage, true)
	if err != nil {
		return err
	}
	dirOpen := true
	defer func() {
		if dirOpen {
			_ = dir.Close()
		}
		_ = removeTree(root, stage)
	}()
	if err := privateDirectory(dir); err != nil {
		return err
	}
	state := diskState{ID: session.ID, Name: session.Name, Model: session.Model, ContextStart: &session.ContextStart, Cwd: session.Cwd}
	state.Created = now()
	if err := writeState(dir, state); err != nil {
		return err
	}
	if copyImages != nil {
		if err := copyImages(root, dir); err != nil {
			return err
		}
	}
	for i, turn := range session.Turns {
		if err := persistTurn(dir, state, turn, nil, false, i+1); err != nil {
			return err
		}
	}
	if err := dir.Close(); err != nil {
		return err
	}
	dirOpen = false
	if err := renameChild(root, stage, session.ID); err != nil {
		return err
	}
	return nil
}

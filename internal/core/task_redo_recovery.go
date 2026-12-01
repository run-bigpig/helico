package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

type taskRedoJournal struct {
	TaskID    string         `json:"taskId"`
	Number    int            `json:"number"`
	Attempt   taskAttempt    `json:"attempt"`
	Checkouts []redoCheckout `json:"checkouts"`
}

func (s *Server) taskRedoFile(id string) string {
	name := sha256.Sum256([]byte(id))
	return filepath.Join(s.dataHome, "task-redos", hex.EncodeToString(name[:])+".json")
}

func (s *Server) writeTaskRedo(journal taskRedoJournal) error {
	file := s.taskRedoFile(journal.TaskID)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	return privatejson.Write(file, journal)
}

func (s *Server) removeTaskRedo(id string) {
	if err := os.Remove(s.taskRedoFile(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Remove task redo for %s: %v", id, err)
	}
}

func (s *Server) undoTaskRedo(ctx context.Context, journal taskRedoJournal, original error) error {
	if err := s.recoverTaskRedo(ctx, journal); err != nil {
		return protocol.Reject("worktree-failed", errors.Join(original, err).Error())
	}
	return original
}

func (s *Server) recoverTaskRedo(parent context.Context, journal taskRedoJournal) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 45*time.Second)
	defer cancel()
	task, err := s.db.Task(ctx, journal.TaskID)
	if err != nil {
		return err
	}
	var attempts []json.RawMessage
	if err := json.Unmarshal(task.Attempts, &attempts); err != nil {
		return err
	}
	switch {
	case journal.Number < 1:
		return errors.New("invalid task redo number")
	case len(attempts) >= journal.Number:
		// SQLite may already have committed before the process could remove the journal.
		if !bytes.Equal(attempts[journal.Number-1], encodeJSON(journal.Attempt)) {
			return errors.New("task attempt changed during redo")
		}
	case len(attempts) != journal.Number-1:
		return errors.New("task history changed during redo")
	default:
		for i := len(journal.Checkouts) - 1; i >= 0; i-- {
			checkout := journal.Checkouts[i]
			if checkout.Index < 0 || checkout.Index >= len(task.Repos) {
				return errors.New("task repository changed during redo")
			}
			repo := task.Repos[checkout.Index]
			if repo.Branch == nil || *repo.Branch != checkout.Branch ||
				!fileops.SameDirectory(git.Root(ctx, repo.Path), checkout.Top) {
				return errors.New("task repository changed during redo")
			}
			if checkout.Dir != "" && (repo.WorktreePath == nil || !fileops.SameDirectory(*repo.WorktreePath, checkout.Dir) ||
				!linkedCheckout(ctx, checkout.Top, checkout.Dir)) {
				return errors.New("task worktree changed during redo")
			}
			if err := checkout.restore(ctx); err != nil {
				return fmt.Errorf("restore %s: %w", repo.Path, err)
			}
		}
	}
	if err := os.Remove(s.taskRedoFile(journal.TaskID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Server) recoverTaskRedos() {
	dir := filepath.Join(s.dataHome, "task-redos")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("Read task redos: %v", err)
		}
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), ".") || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		journal, err := readTaskRedo(path)
		if err == nil && s.taskRedoFile(journal.TaskID) == path {
			err = s.recoverTaskRedo(s.ctx, journal)
		}
		if err != nil {
			log.Printf("Recover task redo %s: %v", path, err)
		}
	}
}

func readTaskRedo(path string) (taskRedoJournal, error) {
	var journal taskRedoJournal
	data, err := os.ReadFile(path)
	if err != nil {
		return journal, err
	}
	err = json.Unmarshal(data, &journal)
	return journal, err
}

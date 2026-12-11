package managedskill

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"helico/internal/fileops"
)

const skillMarker = ".helico-managed"

func skillHash(data []byte) []byte {
	hash := sha256.Sum256(data)
	return []byte(hex.EncodeToString(hash[:]))
}

func matchesManagedSkill(dir *os.Root, data []byte) bool {
	marker, err := dir.ReadFile(skillMarker)
	return err == nil && bytes.Equal(marker, skillHash(data))
}

func IsManagedSkill(path string, data []byte) bool {
	dir, err := os.OpenRoot(path)
	if err != nil {
		return false
	}
	defer dir.Close()
	return matchesManagedSkill(dir, data)
}

func Install(root, name string, skill []byte) error {
	path := filepath.Join(root, name)
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Publish the document and its ownership marker together on first install.
		var temp string
		temp, err = os.MkdirTemp(root, ".helico-skill-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temp)
		if err := os.WriteFile(filepath.Join(temp, "SKILL.md"), skill, 0600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(temp, skillMarker), skillHash(skill), 0600); err != nil {
			return err
		}
		if publishErr := os.Rename(temp, path); publishErr == nil {
			return nil
		} else if info, err = os.Lstat(path); err != nil {
			return publishErr
		}
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s skill path already exists", name)
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	current, err := dir.ReadFile("SKILL.md")
	if err != nil {
		return fmt.Errorf("%s skill already exists", name)
	}
	marker, err := dir.ReadFile(skillMarker)
	if err != nil {
		return fmt.Errorf("%s skill already exists or was edited by the user", name)
	}
	if bytes.Equal(current, skill) {
		if bytes.Equal(marker, skillHash(skill)) {
			return nil
		}
		// A previous upgrade may have stopped after replacing the document.
		if digest, err := hex.DecodeString(string(marker)); err == nil && len(digest) == sha256.Size {
			return replaceSkillFile(filepath.Join(path, skillMarker), skillHash(skill))
		}
	}
	if !bytes.Equal(marker, skillHash(current)) {
		return fmt.Errorf("%s skill already exists or was edited by the user", name)
	}
	if err := replaceSkillFile(filepath.Join(path, "SKILL.md"), skill); err != nil {
		return err
	}
	return replaceSkillFile(filepath.Join(path, skillMarker), skillHash(skill))
}

func replaceSkillFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".skill-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return fileops.Rename(context.Background(), tmp.Name(), path)
}

func Remove(root, name string) error {
	path := filepath.Join(root, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	current, readErr := dir.ReadFile("SKILL.md")
	if readErr != nil || !matchesManagedSkill(dir, current) {
		return nil
	}
	if err := dir.Remove("SKILL.md"); err != nil {
		return err
	}
	if err := dir.Remove(skillMarker); err != nil {
		return err
	}
	if err := dir.Close(); err != nil {
		return err
	}
	// An unrelated file added to the directory should survive.
	_ = os.Remove(path)
	return nil
}

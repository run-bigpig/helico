package imagegen

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"helico/internal/fileops"
)

//go:embed skills/helico-image/SKILL.md
var skill []byte

const SkillName = "helico-image"
const skillMarker = ".helico-managed"

func skillHash(data []byte) []byte {
	hash := sha256.Sum256(data)
	return []byte(hex.EncodeToString(hash[:]))
}

func InstallSkill(root string) error {
	path := filepath.Join(root, SkillName)
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	// A newly created directory is ours. Existing directories must have our ownership marker.
	created := false
	if err := os.Mkdir(path, 0700); err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return errors.New("helico-image skill path already exists")
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	current, err := dir.ReadFile("SKILL.md")
	switch {
	case created && errors.Is(err, os.ErrNotExist):
	case err == nil:
		marker, markErr := dir.ReadFile(skillMarker)
		if markErr != nil || !bytes.Equal(marker, skillHash(current)) {
			return errors.New("helico-image skill already exists or was edited by the user")
		}
		if bytes.Equal(current, skill) {
			return nil
		}
	default:
		return errors.New("helico-image skill already exists")
	}
	tmp, err := os.CreateTemp(path, ".skill-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(skill)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	if err := fileops.Rename(context.Background(), tmp.Name(), filepath.Join(path, "SKILL.md")); err != nil {
		return err
	}
	return dir.WriteFile(skillMarker, skillHash(skill), 0600)
}

func RemoveSkill(root string) error {
	path := filepath.Join(root, SkillName)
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
	marker, markErr := dir.ReadFile(skillMarker)
	current, readErr := dir.ReadFile("SKILL.md")
	if markErr != nil || readErr != nil || !bytes.Equal(marker, skillHash(current)) {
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

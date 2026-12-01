package privatejson

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"helico/internal/fileops"
)

func Write(path string, value any) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".private-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if err := json.NewEncoder(temp).Encode(value); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return fileops.Rename(context.Background(), temp.Name(), path)
}

// Read returns valid JSON read within a one MiB limit, or nil if it is unavailable.
func Read(path string) json.RawMessage {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil || !json.Valid(raw) {
		return nil
	}
	return raw
}

//go:build !windows

package fileops

import (
	"context"
	"os"
)

func Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(from, to)
}

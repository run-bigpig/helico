//go:build !darwin

package update

import (
	"context"
	"errors"
)

func WritableMacBundle(_ string) string { return "" }

func ReplaceMacBundle(_ context.Context, _, _ string, _ []string) error {
	return errors.New("macOS bundle requires macOS")
}

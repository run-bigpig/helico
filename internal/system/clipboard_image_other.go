//go:build !linux || gtk3

package system

import "context"

func readClipboardImage(context.Context) (string, error) { return "", nil }

func writeClipboardImage(context.Context, []byte) (bool, error) { return false, nil }

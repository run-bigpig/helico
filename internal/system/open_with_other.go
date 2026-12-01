//go:build !darwin

package system

func openWithIcon(string) *string { return nil }

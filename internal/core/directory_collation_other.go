//go:build !windows

package core

func directoryNameComparator(fallback func(string, string) int) (func(string, string) int, func()) {
	return fallback, func() {}
}

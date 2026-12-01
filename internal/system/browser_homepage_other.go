//go:build !darwin

package system

import "context"

func safariHomepage(context.Context, string) string { return "" }

//go:build (!android && !ios) || !cgo

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "Build Helico Mobile with wails3 task android:package or wails3 task ios:package on a supported build host.")
	os.Exit(1)
}

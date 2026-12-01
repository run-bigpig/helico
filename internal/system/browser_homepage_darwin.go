package system

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

func defaultBrowserID() string {
	return application.InvokeSyncWithResult(func() string {
		workspace := objc.ID(objc.GetClass("NSWorkspace")).Send(objc.RegisterName("sharedWorkspace"))
		address := objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), "https://example.com/")
		url := objc.ID(objc.GetClass("NSURL")).Send(objc.RegisterName("URLWithString:"), address)
		app := workspace.Send(objc.RegisterName("URLForApplicationToOpenURL:"), url)
		if app == 0 {
			return ""
		}
		bundle := objc.ID(objc.GetClass("NSBundle")).Send(objc.RegisterName("bundleWithURL:"), app)
		id := bundle.Send(objc.RegisterName("bundleIdentifier"))
		if browser := browserApplicationID(objc.Send[string](id, objc.RegisterName("UTF8String"))); browser != "" {
			return browser
		}
		name := app.Send(objc.RegisterName("lastPathComponent"))
		return browserApplicationID(objc.Send[string](name, objc.RegisterName("UTF8String")))
	})
}

func safariHomepage(ctx context.Context, home string) string {
	if !filepath.IsAbs(home) {
		return ""
	}
	for _, directory := range []string{
		"Library/Containers/com.apple.Safari/Data/Library/Preferences",
		"Library/Preferences",
	} {
		file := filepath.Join(home, directory, "com.apple.Safari.plist")
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if address := safariPlistHomepage(ctx, file); address != "" {
			return address
		}
	}
	return ""
}

func safariPlistHomepage(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", "HomePage", "raw", "-o", "-", path)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return ""
	}
	const limit = 8192
	data, err := io.ReadAll(io.LimitReader(stdout, limit+1))
	if err != nil || len(data) > limit {
		cancel()
		_ = cmd.Wait()
		return ""
	}
	if cmd.Wait() != nil {
		return ""
	}
	return homepageURL(strings.TrimSpace(string(data)))
}

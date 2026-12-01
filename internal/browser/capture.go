package browser

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	js "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
)

//go:embed capture_page.js
var capturePageScript string

type PageContext struct {
	URL      string            `json:"url"`
	Title    string            `json:"title"`
	Text     string            `json:"text"`
	Selector *string           `json:"selector"`
	HTML     string            `json:"html"`
	Styles   map[string]string `json:"styles"`
	JPEG     []byte            `json:"jpeg,omitempty"`
}

func (host *Host) capture(ctx context.Context, tab *hostedTab, mode, accent string) (*PageContext, error) {
	switch mode {
	case "page", "selection", "element", "region":
	default:
		return nil, invalidAction()
	}
	if len(utf16.Encode([]rune(accent))) > 100 {
		return nil, invalidAction()
	}
	if accent == "" {
		accent = "Highlight"
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	host.mu.Lock()
	if tab.info.Debugging {
		host.mu.Unlock()
		return nil, &HostError{Reason: "browser-debugging", Message: "close DevTools before capturing the page"}
	}
	if tab.captureCancel != nil {
		host.mu.Unlock()
		return nil, &HostError{Reason: "browser-capture-active", Message: "complete or cancel the current selection"}
	}
	tab.captureCancel = cancel
	host.mu.Unlock()
	defer func() {
		host.mu.Lock()
		tab.captureCancel = nil
		host.mu.Unlock()
	}()
	return tab.page.capture(ctx, mode, accent)
}

func (host *Host) cancelCapture(tab *hostedTab) {
	host.mu.Lock()
	cancel := tab.captureCancel
	host.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (tab *Tab) capture(ctx context.Context, mode, accent string) (*PageContext, error) {
	var target *chromedp.Target
	world, err := runTab(ctx, tab, func(ctx context.Context, selected *chromedp.Target) (js.ExecutionContextID, error) {
		target = selected
		frames, err := cdp.Call(ctx, target, page.GetFrameTree, cdp.Empty{})
		if err != nil {
			return 0, err
		}
		world, err := cdp.Call(ctx, target, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
			FrameID: frames.FrameTree.Frame.ID, WorldName: "helico capture",
		})
		return world.ExecutionContextID, err
	})
	if err != nil {
		if ctx.Err() != nil || tab.ctx.Err() != nil {
			return nil, nil
		}
		return nil, err
	}
	name := "__helico_capture_" + uuid.NewString()
	key, _ := json.Marshal(name)
	input, _ := json.Marshal(map[string]string{"mode": mode, "key": name, "accent": accent})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(tab.ctx, cancel)
	defer stop()
	if mode == "element" || mode == "region" {
		defer func() {
			cleanup, cancel := context.WithTimeout(tab.ctx, 2*time.Second)
			defer cancel()
			_, _ = cdp.Call(cleanup, target, js.Evaluate, js.EvaluateParams{
				ContextID: world, Expression: "globalThis[" + string(key) + "]?.()",
			})
		}()
	}
	// The renderer waits for user input while surface frames and pointer events keep flowing.
	result, err := cdp.Call(ctx, target, js.Evaluate, js.EvaluateParams{
		ContextID: world, Expression: capturePageScript + "(" + string(input) + ")",
		ReturnByValue: new(true), AwaitPromise: new(true),
	})
	if err != nil {
		// Navigating or closing the tab destroys the isolated world and cancels the selection.
		if ctx.Err() != nil || tab.ctx.Err() != nil || captureWorldGone(err) {
			return nil, nil
		}
		return nil, err
	}
	if result.ExceptionDetails != nil || result.Result == nil {
		return nil, &HostError{Reason: "browser-capture-failed", Message: "the browser could not capture the page"}
	}
	var picked *struct {
		Context PageContext
		Clip    *page.Viewport
	}
	if err := json.Unmarshal(result.Result.Value, &picked); err != nil || picked == nil {
		return nil, err
	}
	if mode == "selection" {
		return &picked.Context, nil
	}
	picked.Context.JPEG, err = runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) ([]byte, error) {
		// Confirm that the screenshot and page context still refer to the same document.
		if _, err := cdp.Call(ctx, target, js.Evaluate, js.EvaluateParams{ContextID: world, Expression: "true"}); err != nil {
			return nil, err
		}
		params := page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: new(int64(80))}
		if picked.Clip != nil {
			view, err := cdp.Call(ctx, target, page.GetLayoutMetrics, cdp.Empty{})
			if err != nil {
				return nil, err
			}
			picked.Clip.X += view.CSSVisualViewport.PageX
			picked.Clip.Y += view.CSSVisualViewport.PageY
			picked.Clip.Scale = 1
			params.Clip, params.CaptureBeyondViewport = picked.Clip, new(true)
		}
		shot, err := cdp.Call(ctx, target, page.CaptureScreenshot, params)
		return shot.Data, err
	})
	if err != nil && (ctx.Err() != nil || tab.ctx.Err() != nil || captureWorldGone(err)) {
		return nil, nil
	}
	return &picked.Context, err
}

func captureWorldGone(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "context was destroyed") || strings.Contains(message, "cannot find context") ||
		strings.Contains(message, "execution context is not available")
}

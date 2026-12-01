package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
)

type Viewport struct {
	Width  int64 `json:"width"`
	Height int64 `json:"height"`
}

func (view Viewport) valid() bool {
	return view.Width >= 320 && view.Width <= 3840 && view.Height >= 240 && view.Height <= 2160
}

// Engine owns Chromium and its persistent profile independently of desktop windows.
type Engine struct {
	ctx        context.Context
	stop       func()
	closeOnce  sync.Once
	closeError error
}

func OpenEngine(parent context.Context, executable, profile string) (*Engine, error) {
	return openEngine(parent, executable, profile, "")
}

func openEngine(parent context.Context, executable, profile, proxy string, extra ...chromedp.ExecAllocatorOption) (*Engine, error) {
	if !filepath.IsAbs(executable) || !filepath.IsAbs(profile) {
		return nil, errors.New("browser executable and profile must be absolute paths")
	}
	if err := os.MkdirAll(profile, 0700); err != nil {
		return nil, err
	}
	options := []chromedp.ExecAllocatorOption{
		chromedp.ExecPath(executable), chromedp.UserDataDir(profile), chromedp.Headless,
		chromedp.NoFirstRun, chromedp.NoDefaultBrowserCheck,
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-sync", true),
		chromedp.Flag("no-sandbox", false),
	}
	if proxy != "" {
		options = append(options, chromedp.ProxyServer(proxy), chromedp.Flag("proxy-bypass-list", "<-loopback>"))
	}
	allocator, stopAllocator := chromedp.NewExecAllocator(parent, append(options, extra...)...)
	ctx, cancel := chromedp.NewContext(allocator)
	stop := func() { cancel(); stopAllocator() }
	startupLimit := time.AfterFunc(25*time.Second, cancel)
	err := chromedp.Do(ctx)
	if !startupLimit.Stop() && err == nil {
		err = context.DeadlineExceeded
	}
	if err != nil {
		stop()
		return nil, fmt.Errorf("start Chromium: %w", err)
	}
	return &Engine{ctx: ctx, stop: stop}, nil
}

func (engine *Engine) Close() error {
	engine.closeOnce.Do(func() {
		defer engine.stop()
		ctx, cancel := context.WithTimeout(engine.ctx, 5*time.Second)
		defer cancel()
		engine.closeError = chromedp.Cancel(ctx)
	})
	return engine.closeError
}

type Tab struct {
	ID          string
	ctx         context.Context
	close       context.CancelFunc
	commands    chan struct{}
	refs        snapshotRefs
	diagnostics browserDiagnostics
}

func (engine *Engine) NewTab(ctx context.Context, viewport Viewport) (*Tab, error) {
	if !viewport.valid() {
		return nil, errors.New("invalid browser viewport")
	}
	tabCtx, closeTab := chromedp.NewContext(engine.ctx)
	attachCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	stop := context.AfterFunc(attachCtx, closeTab)
	err := chromedp.Do(tabCtx)
	if !stop() && err == nil {
		err = attachCtx.Err()
	}
	if err != nil {
		closeTab()
		return nil, fmt.Errorf("attach Chromium tab: %w", err)
	}
	tab := &Tab{ID: uuid.NewString(), ctx: tabCtx, close: closeTab, commands: make(chan struct{}, 1)}
	if err := tab.Resize(ctx, viewport); err != nil {
		tab.Close()
		return nil, err
	}
	return tab, nil
}

func (tab *Tab) Close() { tab.close() }

func runTab[T any](ctx context.Context, tab *Tab, action chromedp.Action[T]) (T, error) {
	var zero T
	select {
	case tab.commands <- struct{}{}:
		defer func() { <-tab.commands }()
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-tab.ctx.Done():
		return zero, tab.ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	commandCtx, cancel := context.WithTimeout(tab.ctx, 35*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	return chromedp.Run(commandCtx, action)
}

func (tab *Tab) Resize(ctx context.Context, view Viewport) error {
	if !view.valid() {
		return errors.New("invalid browser viewport")
	}
	_, err := runTab(ctx, tab, chromedp.EmulateViewport(view.Width, view.Height))
	return err
}

func (tab *Tab) Navigate(ctx context.Context, address string) error {
	if _, err := navigationURL(address); err != nil {
		return err
	}
	_, err := runTab(ctx, tab, chromedp.Navigate(address))
	return err
}

func navigationURL(address string) (*url.URL, error) {
	target, err := url.Parse(address)
	if err != nil || len(address) > 4096 || address != "about:blank" &&
		(target.Hostname() == "" || target.User != nil || target.Scheme != "http" && target.Scheme != "https") {
		return nil, errors.New("invalid browser URL")
	}
	return target, nil
}

func (tab *Tab) Click(ctx context.Context, x, y float64) error {
	if math.IsNaN(x) || math.IsNaN(y) || x < 0 || y < 0 || x > 3840 || y > 2160 {
		return errors.New("invalid pointer coordinates")
	}
	_, err := runTab(ctx, tab, chromedp.MouseClickXY(x, y))
	return err
}

func (tab *Tab) InsertText(ctx context.Context, text string) error {
	if len(text) > 40_000 {
		return errors.New("browser text is too long")
	}
	_, err := runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (cdp.Empty, error) {
		return cdp.Call(ctx, target, input.InsertText, input.InsertTextParams{Text: text})
	})
	return err
}

func (tab *Tab) Snapshot(ctx context.Context) (accessibility.GetFullAXTreeResult, error) {
	return runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (accessibility.GetFullAXTreeResult, error) {
		return cdp.Call(ctx, target, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{})
	})
}

func accessibleString(value *accessibility.Value) string {
	var text string
	if value != nil {
		_ = json.Unmarshal(value.Value, &text)
	}
	return text
}

func (tab *Tab) PageTitle(ctx context.Context) (string, error) {
	return runTab(ctx, tab, chromedp.Title())
}

func (tab *Tab) Location(ctx context.Context) (string, error) {
	return runTab(ctx, tab, chromedp.Location())
}

func (tab *Tab) History(ctx context.Context, direction string) error {
	if direction == "reload" {
		_, err := runTab(ctx, tab, chromedp.Reload())
		return err
	}
	entry, err := tab.historyEntry(ctx, direction)
	if err != nil || entry == nil {
		return err
	}
	return tab.navigateToHistoryEntry(ctx, entry.ID)
}

func (tab *Tab) historyEntry(ctx context.Context, direction string) (*page.NavigationEntry, error) {
	var offset int64
	switch direction {
	case "back":
		offset = -1
	case "forward":
		offset = 1
	default:
		return nil, errors.New("invalid browser history direction")
	}
	history, err := runTab(ctx, tab, chromedp.NavigationEntries())
	if err != nil {
		return nil, err
	}
	index := history.CurrentIndex + offset
	if index < 0 || index >= int64(len(history.Entries)) {
		return nil, nil
	}
	return history.Entries[index], nil
}

func (tab *Tab) navigateToHistoryEntry(ctx context.Context, id int64) error {
	_, err := runTab(ctx, tab, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		loading, cancel := context.WithCancel(ctx)
		defer cancel()
		var restored atomic.Bool
		// A cached page is ready after restoration without a new load event.
		if err := chromedp.Listen(loading, func(event any) {
			if nav, ok := event.(*page.EventFrameNavigated); ok && nav.Type == page.NavigationTypeBackForwardCacheRestore &&
				nav.Frame != nil && nav.Frame.ParentID == "" {
				restored.Store(true)
				cancel()
			}
		}); err != nil {
			return err
		}
		_, err := chromedp.NavigateToHistoryEntry(id)(loading, target)
		if restored.Load() && ctx.Err() == nil {
			return nil
		}
		return err
	}))
	return err
}

func (tab *Tab) JPEG(ctx context.Context, quality int) ([]byte, error) {
	return tab.captureJPEG(ctx, quality, false, "")
}

func (tab *Tab) screenshot(ctx context.Context, fullPage bool, ref string) ([]byte, error) {
	return tab.captureJPEG(ctx, 85, fullPage, ref)
}

func (tab *Tab) captureJPEG(ctx context.Context, quality int, fullPage bool, ref string) ([]byte, error) {
	if quality < 1 || quality > 100 {
		return nil, errors.New("invalid browser screenshot quality")
	}
	return runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) ([]byte, error) {
		params := page.CaptureScreenshotParams{
			Format: page.CaptureScreenshotFormatJpeg, Quality: new(int64(quality)), FromSurface: new(true),
		}
		if ref != "" || fullPage {
			layout, err := cdp.Call(ctx, target, page.GetLayoutMetrics, cdp.Empty{})
			if err != nil {
				return nil, err
			}
			clip := page.Viewport{Width: layout.CSSContentSize.Width, Height: layout.CSSContentSize.Height, Scale: 1}
			if ref != "" {
				id, err := tab.node(ctx, target, ref)
				if err != nil {
					return nil, err
				}
				bounds, err := cdp.Call(ctx, target, dom.GetBoxModel, dom.GetBoxModelParams{BackendNodeID: id})
				if err != nil {
					return nil, err
				}
				border := bounds.Model.Border
				if len(border) != 8 {
					return nil, &HostError{Reason: "browser-element-hidden", Message: "the element is not visible"}
				}
				left, right := min(border[0], border[2], border[4], border[6]), max(border[0], border[2], border[4], border[6])
				top, bottom := min(border[1], border[3], border[5], border[7]), max(border[1], border[3], border[5], border[7])
				clip = page.Viewport{X: max(0, left+float64(layout.CSSLayoutViewport.PageX)), Y: max(0, top+float64(layout.CSSLayoutViewport.PageY)), Width: right - left, Height: bottom - top, Scale: 1}
			}
			if clip.Width <= 0 || clip.Height <= 0 || clip.Width*clip.Height > 40_000_000 {
				return nil, &HostError{Reason: "browser-screenshot-size", Message: "the screenshot dimensions are out of range"}
			}
			params.Clip, params.CaptureBeyondViewport = &clip, new(true)
		}
		frame, err := cdp.Call(ctx, target, page.CaptureScreenshot, params)
		return frame.Data, err
	})
}

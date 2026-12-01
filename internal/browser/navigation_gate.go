package browser

import (
	"context"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func (tab *Tab) installNavigationGate(ctx context.Context, allow func(context.Context, *url.URL) bool, changed func(), frameChanged func(cdp.FrameID, bool)) error {
	_, err := runTab(ctx, tab, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		tree, err := cdp.Call(ctx, target, page.GetFrameTree, cdp.Empty{})
		if err != nil {
			return err
		}
		var mainFrame atomic.Value
		mainFrame.Store(tree.FrameTree.Frame.ID)
		frameChanged(tree.FrameTree.Frame.ID, true)
		err = chromedp.Listen(tab.ctx, func(event any) {
			tab.diagnostics.observe(event, mainFrame.Load().(cdp.FrameID))
			switch event := event.(type) {
			case *page.EventFrameAttached:
				frameChanged(event.FrameID, true)
			case *page.EventFrameDetached:
				frameChanged(event.FrameID, false)
			case *page.EventFrameNavigated:
				if event.Frame != nil {
					frameChanged(event.Frame.ID, true)
				}
				if event.Frame != nil && event.Frame.ParentID == "" {
					mainFrame.Store(event.Frame.ID)
					if event.Frame.UnreachableURL == "" {
						changed()
					}
				}
			case *page.EventNavigatedWithinDocument:
				if event.FrameID == mainFrame.Load().(cdp.FrameID) {
					changed()
				}
			case *page.EventFrameStoppedLoading:
				if event.FrameID == mainFrame.Load().(cdp.FrameID) {
					changed()
				}
			case *fetch.EventRequestPaused:
				go func() {
					permitted := true
					if event.FrameID == mainFrame.Load().(cdp.FrameID) && event.Request != nil {
						if address, err := url.Parse(event.Request.URL); err == nil && (address.Scheme == "http" || address.Scheme == "https") && !localHost(address.Hostname()) {
							permitted = allow(tab.ctx, address)
						}
					}
					ctx, cancel := context.WithTimeout(tab.ctx, 5*time.Second)
					defer cancel()
					if permitted {
						_, _ = cdp.Call(ctx, target, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: event.RequestID})
					} else {
						_, _ = cdp.Call(ctx, target, fetch.FailRequest, fetch.FailRequestParams{RequestID: event.RequestID, ErrorReason: network.ErrorReasonAborted})
					}
				}()
			}
		})
		if err != nil {
			return err
		}
		if _, err := cdp.Call(ctx, target, network.Enable, network.EnableParams{MaxResourceBufferSize: new(int64(128 << 10)), MaxTotalBufferSize: new(int64(8 << 20))}); err != nil {
			return err
		}
		_, err = cdp.Call(ctx, target, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{
			{ResourceType: network.ResourceTypeDocument, RequestStage: fetch.RequestStageRequest},
		}})
		return err
	}))
	return err
}

package system

import (
	"context"
	"encoding/json"
	"log"
	"runtime"
	"strconv"
	"sync"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/dock"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

const noticeClickEvent = "helico:notification-click"

type Notices struct {
	ctx    context.Context
	native *notifications.NotificationService
	dock   *dock.DockService

	mu      sync.Mutex
	started bool
	closed  bool

	authorizationMu sync.Mutex

	clickMu sync.Mutex
	pending []json.RawMessage
}

type Notice struct {
	Title  string          `json:"title"`
	Body   string          `json:"body"`
	Target json.RawMessage `json:"target"`
}

func NewNotices() (*Notices, func(json.RawMessage)) {
	notices := &Notices{}
	return notices, notices.reveal
}

func (n *Notices) ServiceStartup(ctx context.Context, options application.ServiceOptions) error {
	n.ctx = ctx
	n.native = notifications.New()
	n.native.OnNotificationResponse(n.clicked)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		badge := dock.New()
		if err := badge.ServiceStartup(ctx, options); err == nil {
			n.dock = badge
		}
	}
	return nil
}

func (n *Notices) ServiceShutdown() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	if n.dock != nil {
		_ = n.dock.ServiceShutdown()
	}
	if n.started {
		n.native.OnNotificationResponse(nil)
		return n.native.ServiceShutdown()
	}
	return nil
}

func (n *Notices) Notify(ctx context.Context, notice Notice) bool {
	window := fileWindow(ctx)
	if window == nil || window.Name() != "main" || len(utf16.Encode([]rune(notice.Title))) > 200 ||
		len(utf16.Encode([]rune(notice.Body))) > 1000 || !json.Valid(notice.Target) {
		return false
	}
	if !n.ensureStarted() || runtime.GOOS == "darwin" && !n.authorize(ctx) {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed || ctx.Err() != nil {
		return false
	}
	return n.native.SendNotification(notifications.NotificationOptions{
		ID: uuid.NewString(), Title: notice.Title, Body: notice.Body, Data: map[string]any{"target": string(notice.Target)},
	}) == nil
}

func (n *Notices) ensureStarted() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return false
	}
	if !n.started {
		if err := n.native.ServiceStartup(n.ctx, application.ServiceOptions{}); err != nil {
			return false
		}
		if err := setNotificationDisplayName(); err != nil {
			log.Printf("Set notification display name: %v", err)
		}
		n.started = true
	}
	return true
}

func (n *Notices) authorize(ctx context.Context) bool {
	// AppKit can wait for user consent for minutes. Keep the service lifecycle
	// mutex available so quit can detach the response callback during the prompt.
	n.authorizationMu.Lock()
	defer n.authorizationMu.Unlock()
	if ctx.Err() != nil || n.ctx.Err() != nil {
		return false
	}
	if allowed, err := n.native.CheckNotificationAuthorization(); err == nil && allowed {
		return true
	}
	if ctx.Err() != nil || n.ctx.Err() != nil {
		return false
	}
	allowed, err := n.native.RequestNotificationAuthorization()
	return err == nil && allowed
}

func (n *Notices) SetBadge(ctx context.Context, count int) {
	window := fileWindow(ctx)
	if window == nil || window.Name() != "main" || count < 0 {
		return
	}
	if runtime.GOOS == "linux" {
		setLauncherBadge(count)
		return
	}
	if n.dock != nil {
		if count == 0 {
			_ = n.dock.RemoveBadge()
		} else {
			_ = n.dock.SetBadge(strconv.Itoa(count))
		}
	}
}

func (n *Notices) clicked(result notifications.NotificationResult) {
	if result.Error != nil || result.Response.ActionIdentifier != notifications.DefaultActionIdentifier {
		return
	}
	target, _ := result.Response.UserInfo["target"].(string)
	raw := json.RawMessage(target)
	if !json.Valid(raw) {
		return
	}
	n.reveal(raw)
}

func (n *Notices) reveal(raw json.RawMessage) {
	main, ok := application.Get().Window.GetByName("main")
	if !ok {
		return
	}
	window := main.(*application.WebviewWindow)
	// The main WebView can ask for the target as soon as it becomes visible.
	if len(raw) != 0 {
		n.clickMu.Lock()
		n.pending = append(n.pending, raw)
		n.clickMu.Unlock()
	}
	if window.IsMinimised() {
		window.Restore()
	}
	window.Show()
	window.Focus()
	if len(raw) != 0 {
		window.DispatchWailsEvent(&application.CustomEvent{Name: noticeClickEvent})
	}
}

func (n *Notices) TakeNoticeTargets(ctx context.Context) []json.RawMessage {
	window := fileWindow(ctx)
	if window == nil || window.Name() != "main" {
		return nil
	}
	n.clickMu.Lock()
	defer n.clickMu.Unlock()
	targets := n.pending
	n.pending = nil
	return targets
}

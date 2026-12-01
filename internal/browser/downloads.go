package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	cdpBrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
	"helico/internal/fileops"
)

type DownloadOptions struct {
	Directory string
	Open      func(string) error
	Reveal    func(context.Context, string) error
	Mirror    func(context.Context, string) (string, error)
}

type Download struct {
	ID             string  `json:"id"`
	TabID          string  `json:"tabId"`
	ConversationID *string `json:"conversationId"`
	URL            string  `json:"url"`
	Filename       string  `json:"filename"`
	Path           string  `json:"path"`
	ReceivedBytes  int64   `json:"receivedBytes"`
	TotalBytes     int64   `json:"totalBytes"`
	State          string  `json:"state"`
	Paused         bool    `json:"paused"`
	StartedAt      int64   `json:"startedAt"`
	FinishedAt     *int64  `json:"finishedAt"`
	localPath      string
}

type downloadManager struct {
	host    *Host
	options DownloadOptions
	mu      sync.Mutex
	session *downloadSession
	records map[string]*Download
	order   []string
}

type downloadSession struct {
	browser *chromedp.Browser
	area    string
	pending map[string]string
	mu      sync.Mutex
	events  []any
	wakeup  chan struct{}
	done    chan struct{}
}

func (downloads *downloadManager) attach(engine *Engine) error {
	if !filepath.IsAbs(downloads.options.Directory) {
		return errors.New("browser download directory must be absolute")
	}
	if err := os.MkdirAll(downloads.options.Directory, 0700); err != nil {
		return err
	}
	area, err := os.MkdirTemp(downloads.options.Directory, ".helico-download-")
	if err != nil {
		return err
	}
	session := &downloadSession{
		browser: chromedp.FromContext(engine.ctx).Browser, area: area, pending: make(map[string]string),
		wakeup: make(chan struct{}, 1), done: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(engine.ctx)
	if err := chromedp.ListenBrowser(ctx, session.enqueue); err != nil {
		cancel()
		_ = os.RemoveAll(area)
		return err
	}
	command, end := context.WithTimeout(ctx, 5*time.Second)
	defer end()
	if _, err := cdp.Call(command, session.browser, cdpBrowser.SetDownloadBehavior, cdpBrowser.SetDownloadBehaviorParams{
		Behavior: cdpBrowser.SetDownloadBehaviorBehaviorAllowAndName, DownloadPath: area, EventsEnabled: new(true),
	}); err != nil {
		cancel()
		_ = os.RemoveAll(area)
		return err
	}
	downloads.mu.Lock()
	downloads.session = session
	downloads.mu.Unlock()
	go downloads.receive(ctx, session, cancel)
	return nil
}

func (downloads *downloadManager) close() {
	downloads.mu.Lock()
	session := downloads.session
	downloads.mu.Unlock()
	if session != nil {
		<-session.done
	}
}

func (session *downloadSession) enqueue(event any) {
	switch event.(type) {
	case *cdpBrowser.EventDownloadWillBegin, *cdpBrowser.EventDownloadProgress:
	default:
		return
	}
	session.mu.Lock()
	session.events = append(session.events, event)
	session.mu.Unlock()
	select {
	case session.wakeup <- struct{}{}:
	default:
	}
}

func (downloads *downloadManager) receive(ctx context.Context, session *downloadSession, cancel context.CancelFunc) {
	defer close(session.done)
	defer cancel()
	defer func() {
		_ = os.RemoveAll(session.area)
		for id, name := range session.pending {
			_ = os.Remove(name)
			downloads.finish(id, "interrupted")
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-session.wakeup:
		}
		session.mu.Lock()
		events := session.events
		session.events = nil
		session.mu.Unlock()
		for _, event := range events {
			switch event := event.(type) {
			case *cdpBrowser.EventDownloadWillBegin:
				downloads.start(ctx, session, event)
			case *cdpBrowser.EventDownloadProgress:
				downloads.progress(ctx, session, event)
			}
		}
	}
}

func (downloads *downloadManager) start(ctx context.Context, session *downloadSession, event *cdpBrowser.EventDownloadWillBegin) {
	if len(event.GUID) != 36 || uuid.Validate(event.GUID) != nil {
		return
	}
	host := downloads.host
	host.mu.Lock()
	tab := host.frames[event.FrameID]
	record := &Download{ID: event.GUID, URL: event.URL, Filename: event.SuggestedFilename,
		State: "progressing", StartedAt: time.Now().UnixMilli()}
	if tab != nil {
		record.TabID, record.ConversationID = tab.info.ID, tab.info.ConversationID
	}
	host.mu.Unlock()
	if tab == nil {
		downloads.cancel(ctx, session, event.GUID)
		return
	}
	path, err := reserveDownload(downloads.options.Directory, event.SuggestedFilename)
	if err != nil {
		record.State, record.FinishedAt = "interrupted", new(time.Now().UnixMilli())
		downloads.cancel(ctx, session, event.GUID)
	} else {
		record.Path, record.Filename = path, filepath.Base(path)
		session.pending[record.ID] = path
	}
	downloads.mu.Lock()
	downloads.records[record.ID] = record
	downloads.order = append(downloads.order, record.ID)
	downloads.trim()
	downloads.mu.Unlock()
	downloads.publish()
}

func (downloads *downloadManager) progress(ctx context.Context, session *downloadSession, event *cdpBrowser.EventDownloadProgress) {
	path, exists := session.pending[event.GUID]
	if !exists {
		if event.State == cdpBrowser.DownloadProgressStateCompleted && len(event.GUID) == 36 && uuid.Validate(event.GUID) == nil {
			_ = os.Remove(filepath.Join(session.area, event.GUID))
		}
		return
	}
	downloads.mu.Lock()
	record := downloads.records[event.GUID]
	received, total := max(0, int64(event.ReceivedBytes)), max(0, int64(event.TotalBytes))
	changed := record.ReceivedBytes != received || record.TotalBytes != total
	record.ReceivedBytes, record.TotalBytes = received, total
	downloads.mu.Unlock()
	if event.State == cdpBrowser.DownloadProgressStateInProgress {
		if changed {
			downloads.publish()
		}
		return
	}
	delete(session.pending, event.GUID)
	state := "cancelled"
	if event.State == cdpBrowser.DownloadProgressStateCompleted {
		state = "completed"
		if err := fileops.Rename(ctx, filepath.Join(session.area, event.GUID), path); err != nil {
			state = "interrupted"
			_ = os.Remove(path)
		} else if downloads.options.Mirror != nil {
			mirror, err := downloads.options.Mirror(ctx, path)
			if err != nil {
				state = "interrupted"
			} else {
				downloads.mu.Lock()
				record.localPath, record.Path = path, mirror
				downloads.mu.Unlock()
			}
		}
	} else {
		_ = os.Remove(path)
	}
	downloads.finish(event.GUID, state)
}

func (downloads *downloadManager) finish(id, state string) {
	downloads.mu.Lock()
	if record := downloads.records[id]; record != nil {
		record.State, record.FinishedAt = state, new(time.Now().UnixMilli())
		downloads.trim()
	}
	downloads.mu.Unlock()
	downloads.publish()
}

// Caller holds downloads.mu.
func (downloads *downloadManager) trim() {
	finished := 0
	for i := len(downloads.order) - 1; i >= 0; i-- {
		id := downloads.order[i]
		if downloads.records[id].FinishedAt != nil {
			finished++
			if finished > 100 {
				delete(downloads.records, id)
			}
		}
	}
	downloads.order = slices.DeleteFunc(downloads.order, func(id string) bool { return downloads.records[id] == nil })
}

func (downloads *downloadManager) list() []Download {
	downloads.mu.Lock()
	defer downloads.mu.Unlock()
	result := make([]Download, 0, len(downloads.order))
	for i := len(downloads.order) - 1; i >= 0; i-- {
		result = append(result, *downloads.records[downloads.order[i]])
	}
	return result
}

func (downloads *downloadManager) publish() {
	downloads.host.wire.Emit(map[string]any{"event": "downloads", "downloads": downloads.list()})
}

func (downloads *downloadManager) cancel(ctx context.Context, session *downloadSession, id string) error {
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	_, err := cdp.Call(ctx, session.browser, cdpBrowser.CancelDownload, cdpBrowser.CancelDownloadParams{GUID: id})
	return err
}

func (downloads *downloadManager) action(ctx context.Context, id, action string) error {
	if action != "cancel" && action != "open" && action != "reveal" {
		return invalidAction()
	}
	downloads.mu.Lock()
	var record Download
	if found := downloads.records[id]; found != nil {
		record = *found
	}
	session := downloads.session
	downloads.mu.Unlock()
	if record.ID == "" {
		return &HostError{Reason: "browser-download-not-found", Message: "找不到此下载记录"}
	}
	if action == "cancel" {
		if record.FinishedAt != nil || session == nil {
			return &HostError{Reason: "browser-download-finished", Message: "下载已经结束"}
		}
		return downloads.cancel(ctx, session, id)
	}
	if record.State != "completed" {
		return &HostError{Reason: "browser-download-incomplete", Message: "文件尚未下载完成"}
	}
	local := record.localPath
	if local == "" {
		local = record.Path
	}
	if info, err := os.Stat(local); err != nil || !info.Mode().IsRegular() {
		return &HostError{Reason: "browser-download-missing", Message: "下载文件已移动或删除"}
	}
	if action == "open" && downloads.options.Open != nil {
		return downloads.options.Open(local)
	}
	if action == "reveal" && downloads.options.Reveal != nil {
		return downloads.options.Reveal(ctx, local)
	}
	return &HostError{Reason: "browser-download-unavailable", Message: "the desktop file handler is unavailable"}
}

var reservedDownload = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9¹²³]|lpt[1-9¹²³])(?:\.|$)`)

func reserveDownload(directory, suggestion string) (string, error) {
	name := path.Base(strings.ReplaceAll(suggestion, `\`, "/"))
	name = strings.TrimRight(strings.Map(func(character rune) rune {
		if character < 0x20 || strings.ContainsRune(`<>:"/\|?*`, character) {
			return '_'
		}
		return character
	}, name), ". ")
	if len(name) > 180 {
		name = name[:180]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
		name = strings.TrimRight(name, ". ")
	}
	if name == "" {
		name = "download"
	} else if reservedDownload.MatchString(name) {
		name = "download-" + name
	}
	extension := filepath.Ext(name)
	stem := strings.TrimSuffix(name, extension)
	for index := range 10_000 {
		candidate := name
		if index != 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, index, extension)
		}
		path := filepath.Join(directory, candidate)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", errors.New("could not reserve a browser download filename")
}

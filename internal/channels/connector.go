package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"helico/internal/attachments"
)

var retryDelays = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}

type platformOptions struct {
	api       string
	fileHosts []string
	retry     []time.Duration
}

// All HTTP requests use explicit endpoints and refuse redirects, so a redirect
// cannot forward credentials or turn a platform attachment into a local request.
var platformHTTP = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       30 * time.Second,
}

func callJSON(ctx context.Context, method, address string, body any, headers map[string]string, reply any) (int, http.Header, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return 0, nil, errors.New("invalid platform request")
	}
	if reader != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := platformHTTP.Do(req)
	if err != nil {
		return 0, nil, errors.New("platform request failed")
	}
	defer res.Body.Close()
	err = json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(reply)
	return res.StatusCode, res.Header, err
}

func download(ctx context.Context, address string, headers map[string]string, imageOnly bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("invalid attachment request")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := platformHTTP.Do(req)
	if err != nil {
		return nil, errors.New("attachment download failed")
	}
	defer res.Body.Close()
	kind := res.Header.Get("Content-Type")
	if res.StatusCode != http.StatusOK || strings.Contains(kind, "json") || imageOnly && !strings.HasPrefix(kind, "image/") {
		return nil, errors.New("platform did not return an image")
	}
	max := int64(attachments.MaxBytes)
	if res.ContentLength > max {
		return nil, errors.New("attachment too large")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil || int64(len(data)) > max {
		return nil, errors.New("attachment read failed or exceeded size limit")
	}
	return data, nil
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func retryAfter(header http.Header, name string) *int64 {
	seconds, err := strconv.ParseFloat(header.Get(name), 64)
	if err != nil || !(seconds > 0) {
		seconds = 1
	}
	value := int64(min(seconds, 3600) * 1000)
	return &value
}

func dialPlatform(ctx context.Context, address string) (*websocket.Conn, error) {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "wss" && parsed.Scheme != "ws") {
		return nil, errors.New("invalid platform WebSocket")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPClient: platformHTTP})
	if err != nil {
		return nil, errors.New("platform WebSocket connection failed")
	}
	conn.SetReadLimit(2 << 20)
	return conn, nil
}

func sendFrame(ctx context.Context, ws *websocket.Conn, kind websocket.MessageType, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return ws.Write(ctx, kind, body)
}

func sendJSON(ctx context.Context, ws *websocket.Conn, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return sendFrame(ctx, ws, websocket.MessageText, data)
}

func pingSocket(ctx context.Context, ws *websocket.Conn) {
	timer := time.NewTicker(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := ws.Ping(pingCtx)
			cancel()
			if err != nil {
				_ = ws.CloseNow()
				return
			}
		}
	}
}

type pendingACK struct {
	expires time.Time
	send    []func()
}

type socketConnector struct {
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	channel   Channel
	emit      Emit
	deliver   func(context.Context, Delivery) DeliverResult
	picture   func(context.Context, string) ([]byte, error)
	mu        sync.Mutex
	pending   map[string]pendingACK
	fileOrder []string
	files     map[string]string
}

func newConnector(ctx context.Context, channel Channel, emit Emit) *socketConnector {
	ctx, cancel := context.WithCancel(ctx)
	return &socketConnector{ctx: ctx, cancel: cancel, done: make(chan struct{}), channel: channel, emit: emit,
		pending: make(map[string]pendingACK), files: make(map[string]string)}
}

func (c *socketConnector) run(delays []time.Duration, connect func(func()) string) {
	if len(delays) == 0 {
		delays = retryDelays
	}
	go func() {
		defer close(c.done)
		attempt := 0
		for c.ctx.Err() == nil {
			if fatal := connect(func() { attempt = 0 }); fatal != "" {
				c.state("failed", fatal, "", "", "")
				return
			}
			c.mu.Lock()
			clear(c.pending)
			c.mu.Unlock()
			if c.ctx.Err() != nil {
				return
			}
			c.state("connecting", "", "", "", "")
			select {
			case <-c.ctx.Done():
				return
			case <-time.After(delays[min(attempt, len(delays)-1)]):
				attempt++
			}
		}
	}()
}

func (c *socketConnector) state(state, failure, tenant, name, bot string) {
	_ = c.emit(Event{Type: "state", ChannelID: c.channel.ID, ChannelState: &ChannelState{
		State: state, Error: stringValue(failure), Tenant: stringValue(tenant), TenantName: stringValue(name), BotUserID: stringValue(bot)}})
}

func (c *socketConnector) receive(event *Incoming, ack func()) {
	if event == nil || !event.Valid() {
		ack()
		return
	}
	c.mu.Lock()
	now := time.Now()
	for key, callbacks := range c.pending {
		if now.After(callbacks.expires) {
			delete(c.pending, key)
		}
	}
	waiting := c.pending[event.EventKey]
	if len(c.pending) < 4096 && len(waiting.send) < 64 {
		waiting.send = append(waiting.send, ack)
		waiting.expires = now.Add(30 * time.Second)
		c.pending[event.EventKey] = waiting
	}
	c.mu.Unlock()
	_ = c.emit(Event{Type: "event", ChannelID: c.channel.ID, Incoming: event})
}

func (c *socketConnector) Accepted(eventKey string) {
	c.mu.Lock()
	waiting := c.pending[eventKey]
	delete(c.pending, eventKey)
	c.mu.Unlock()
	for _, send := range waiting.send {
		send()
	}
}

func (c *socketConnector) rememberFile(ref, locator string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.files[ref]; !exists {
		c.fileOrder = append(c.fileOrder, ref)
		if len(c.fileOrder) > 500 {
			delete(c.files, c.fileOrder[0])
			c.fileOrder = c.fileOrder[1:]
		}
	}
	c.files[ref] = locator
}

func (c *socketConnector) file(ref string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.files[ref]
}

func (c *socketConnector) Deliver(ctx context.Context, job Delivery) DeliverResult {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.ctx, cancel)()
	reply := c.deliver(ctx, job)
	reply.OutboxID = job.OutboxID
	return reply
}

func (c *socketConnector) Fetch(ctx context.Context, requestID string, refs []string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.ctx, cancel)()
	for _, ref := range refs {
		data, err := c.picture(ctx, ref)
		image := Image{RequestID: requestID, Ref: ref, Data: []byte{}, Done: true}
		if err != nil {
			image.Error = stringValue(err.Error())
		}
		for len(data) > attachments.MaxChunk {
			chunk := image
			chunk.Data, chunk.Done = data[:attachments.MaxChunk], false
			if c.emit(Event{Type: "image", Image: &chunk}) != nil {
				return
			}
			data = data[attachments.MaxChunk:]
		}
		if len(data) > 0 {
			image.Data = data
		}
		if c.emit(Event{Type: "image", Image: &image}) != nil {
			return
		}
	}
}

func (c *socketConnector) Stop() {
	c.cancel()
	<-c.done
}

func value(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

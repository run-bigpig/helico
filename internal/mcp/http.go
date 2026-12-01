package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type mcpHeaders struct {
	endpoint *url.URL
	headers  map[string]string
}

func (transport mcpHeaders) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	if strings.EqualFold(request.URL.Host, transport.endpoint.Host) && request.URL.Scheme == transport.endpoint.Scheme {
		for name, value := range transport.headers {
			if !strings.EqualFold(name, "Accept") && !strings.EqualFold(name, "Content-Type") &&
				!strings.EqualFold(name, "Mcp-Session-Id") && !strings.EqualFold(name, "Mcp-Protocol-Version") {
				request.Header.Set(name, value)
			}
		}
	}
	return http.DefaultTransport.RoundTrip(request)
}

func mcpHTTPClient(server ResolvedServer) (*http.Client, error) {
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: mcpHeaders{endpoint, server.Headers}, CheckRedirect: func(next *http.Request, prior []*http.Request) error {
		if len(prior) >= 10 || next.URL.Scheme != endpoint.Scheme || !strings.EqualFold(next.URL.Host, endpoint.Host) {
			return errors.New("the MCP endpoint redirected outside its origin")
		}
		return nil
	}}, nil
}

type httpSession struct {
	endpoint string
	client   *http.Client
	mu       sync.Mutex
	id       string
	version  string
}

func proxyHTTP(ctx context.Context, server ResolvedServer, filter *readOnlyFilter, gate *userMCPGate, input io.ReadCloser, output io.Writer) error {
	client, err := mcpHTTPClient(server)
	if err != nil {
		return err
	}
	session := &httpSession{endpoint: server.URL, client: client}
	defer session.close()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	stopClose := context.AfterFunc(ctx, func() { _ = input.Close() })
	defer stopClose()
	writer := &frameWriter{encoder: json.NewEncoder(output)}
	workers := make(chan struct{}, 32)
	var calls sync.WaitGroup
	write := func(reply message) error {
		err := writer.send(filter.fromServer(reply))
		if err != nil {
			stop()
		}
		return err
	}
	send := func(msg message) error {
		answered := false
		err := session.send(ctx, msg, func(reply message) error {
			answered = answered || reply.method() == "" && string(reply["id"]) == string(msg["id"])
			return write(reply)
		})
		if err != nil && !answered && msg.requested() && ctx.Err() == nil {
			return write(replyError(msg["id"], -32603, err.Error()))
		}
		return nil
	}
	err = scanMessages(input, func(msg message) error {
		if filter.discard(msg) {
			return nil
		}
		if denied := filter.fromAgent(msg); denied != nil {
			return writer.send(denied)
		}
		switch msg.method() {
		case "initialize", "notifications/initialized":
			return send(msg)
		}
		return gate.relay(msg, func(msg message) error {
			if msg.method() == "notifications/cancelled" {
				return send(msg)
			}
			select {
			case workers <- struct{}{}:
				calls.Go(func() {
					defer func() { <-workers }()
					_ = send(msg)
				})
			case <-ctx.Done():
				return ctx.Err()
			default:
				if msg.requested() {
					return write(replyError(msg["id"], -32603, "too many MCP requests at once"))
				}
			}
			return nil
		}, write)
	})
	stop()
	gate.close()
	calls.Wait()
	return err
}

func (session *httpSession) request(ctx context.Context, method string, data []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, session.endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	session.mu.Lock()
	id, version := session.id, session.version
	session.mu.Unlock()
	if method == http.MethodPost {
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("Content-Type", "application/json")
	}
	if id != "" {
		request.Header.Set("Mcp-Session-Id", id)
	}
	if version != "" {
		request.Header.Set("Mcp-Protocol-Version", version)
	}
	return session.client.Do(request)
}

func (session *httpSession) send(ctx context.Context, msg message, receive func(message) error) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	response, err := session.request(ctx, http.MethodPost, data)
	if err != nil {
		return errors.New("could not connect to the MCP endpoint")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("MCP endpoint returned HTTP %d", response.StatusCode)
	}
	if id := response.Header.Get("Mcp-Session-Id"); id != "" {
		session.mu.Lock()
		session.id = id
		session.mu.Unlock()
	}
	if response.StatusCode == http.StatusAccepted || response.StatusCode == http.StatusNoContent {
		return nil
	}
	emit := func(reply message) error {
		if msg.method() == "initialize" {
			if revision := decodeMessage(reply["result"]).text("protocolVersion"); revision != "" {
				session.mu.Lock()
				session.version = revision
				session.mu.Unlock()
			}
		}
		return receive(reply)
	}
	typeName, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if typeName == "text/event-stream" {
		return readMCPEvents(response.Body, emit)
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, maxMessage+1))
	if err != nil || len(data) > maxMessage {
		return errors.New("could not read the MCP endpoint response")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil
	}
	if data[0] == '[' {
		var replies []message
		if err := json.Unmarshal(data, &replies); err != nil {
			return errors.New("invalid MCP endpoint response")
		}
		for _, reply := range replies {
			if reply != nil {
				if err := emit(reply); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if reply := decodeMessage(data); reply != nil {
		return emit(reply)
	}
	return errors.New("invalid MCP endpoint response")
}

func (session *httpSession) close() {
	session.mu.Lock()
	id := session.id
	session.mu.Unlock()
	if id == "" {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if response, err := session.request(ctx, http.MethodDelete, nil); err == nil {
		_ = response.Body.Close()
	}
}

func readMCPEvents(body io.Reader, receive func(message) error) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 32*1024), maxMessage)
	var event bytes.Buffer
	emit := func() error {
		if event.Len() == 0 {
			return nil
		}
		msg := decodeMessage(event.Bytes())
		event.Reset()
		if msg != nil {
			return receive(msg)
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			if err := emit(); err != nil {
				return err
			}
		} else if data, found := bytes.CutPrefix(line, []byte("data:")); found {
			if event.Len()+len(data)+1 > maxMessage {
				return errors.New("MCP event exceeds the message limit")
			}
			data, _ = bytes.CutPrefix(data, []byte(" "))
			event.Write(data)
			event.WriteByte('\n')
		}
	}
	return errors.Join(scanner.Err(), emit())
}

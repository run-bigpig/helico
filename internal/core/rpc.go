package core

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"helico/internal/attachments"
	"helico/internal/imagegen"
	"helico/internal/protocol"
	"helico/internal/sources"
)

type client struct {
	out               chan []byte
	ctx               context.Context
	cancel            context.CancelFunc
	attached          sync.Map
	watching          sync.Map
	wireWatching      sync.Map
	browserViews      sync.Map
	login             *sources.LoginOwner
	uploads           attachments.Uploads
	gateway           bool
	gatewayEndpoint   *http.Server
	mobileMu          sync.Mutex
	mobileID          atomic.Pointer[mobileIdentity]
	mobileBlocked     atomic.Bool
	mobileAttachments sync.Map
	mobileUploads     sync.Map
	mobileObjects     sync.Map
	scopeMu           sync.Mutex
	seenMethod        bool
	channelToolID     atomic.Pointer[string]
	pullRequestToolID atomic.Pointer[string]
	pluginToolID      atomic.Pointer[string]
	terminalToolID    atomic.Pointer[string]
	dshTools          atomic.Pointer[agentToolScope]
	piTools           atomic.Pointer[agentToolScope]
	pullRequests      sync.Map
	usageKinds        atomic.Pointer[[]string]
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, imagegen.Route) {
		s.serveImageCLI(w, r)
		return
	}
	if r.URL.Path == "/remote-gateway" || !validRPCToken(r, s.token) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	s.serveRPC(w, r, nil, nil)
}

func validRPCToken(request *http.Request, expected string) bool {
	return expected != "" && subtle.ConstantTimeCompare([]byte(request.URL.Query().Get("token")), []byte(expected)) == 1
}

func (s *Server) serveRPC(w http.ResponseWriter, r *http.Request, service *mobileService, endpoint *http.Server) {
	// The existing loopback API authenticates with the private endpoint token, including WebViews
	// whose asset origins vary by platform.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(protocol.MaxCoreFrame)
	ctx, cancel := context.WithCancel(s.ctx)
	c := &client{out: make(chan []byte, 128), ctx: ctx, cancel: cancel, gateway: service != nil, gatewayEndpoint: endpoint}
	c.login = &sources.LoginOwner{Notify: func(method string, params any) {
		c.send(protocol.Notification{JSONRPC: "2.0", Method: method, Params: params})
	}}
	s.clientsMu.Lock()
	s.clients[c] = struct{}{}
	s.clientsMu.Unlock()
	defer func() {
		cancel()
		c.uploads.Close()
		s.clientsMu.Lock()
		delete(s.clients, c)
		s.clientsMu.Unlock()
		if c.gateway {
			c.mobileMu.Lock()
			if identity := c.mobileID.Load(); identity != nil {
				service.updateOnline(s.ctx, identity.DeviceID, -1)
			}
			c.mobileMu.Unlock()
		}
	}()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-c.out:
				if c.mobileBlocked.Load() {
					continue
				}
				writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				err := conn.Write(writeCtx, websocket.MessageText, frame)
				stop()
				if err != nil {
					return
				}
			}
		}
	}()
	inflight := make(chan struct{}, 32)
	orderedRequests := make(chan func(), cap(inflight))
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case dispatch := <-orderedRequests:
				dispatch()
			}
		}
	}()
	for {
		_, frame, err := conn.Read(ctx)
		if err != nil {
			return
		}
		request, reply := parseCoreRequest(frame)
		if reply.Error != nil {
			c.send(reply)
			continue
		}
		select {
		case inflight <- struct{}{}:
		case <-ctx.Done():
			return
		}
		dispatch := func() {
			defer func() { <-inflight }()
			reply := s.handle(ctx, c, request, reply)
			if watch, found := reply.Result.(watchedChatPage); found {
				reply.Result = watch.page
				c.send(reply)
				c.finishWatch(watch.watch, watch.page)
			} else {
				c.send(reply)
			}
		}
		switch *request.Method {
		case "sessions.write", "debug.watchWire", "debug.unwatchWire", "debug.wire":
			// xterm sends a paste and Enter separately. A wire subscription precedes its snapshot.
			orderedRequests <- dispatch
		default:
			go dispatch()
		}
	}
}

func (c *client) send(value any) {
	if c.mobileBlocked.Load() || c.ctx != nil && c.ctx.Err() != nil {
		return
	}
	if c.gateway && !c.acceptMobileOutput(value) {
		return
	}
	frame, err := json.Marshal(value)
	if err != nil {
		c.cancel()
		return
	}
	select {
	case c.out <- frame:
	default:
		// Slow subscribers reconnect and take a fresh snapshot.
		c.cancel()
	}
}

func object(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("expected object")
	}
	return fields, nil
}

func parseCoreRequest(frame []byte) (protocol.Request, protocol.Response) {
	var request protocol.Request
	reply := protocol.Response{JSONRPC: "2.0", ID: json.RawMessage("null")}
	if !json.Valid(frame) {
		reply.Error = &protocol.RPCError{Code: -32700, Message: "invalid JSON"}
		return request, reply
	}
	raw, err := object(frame)
	id := raw["id"]
	if err != nil || len(id) == 0 || id[0] == '"' || json.Unmarshal(frame, &request) != nil ||
		request.JSONRPC != "2.0" || request.ID == "" || request.Method == nil {
		reply.Error = &protocol.RPCError{Code: -32600, Message: "invalid request"}
		return request, reply
	}
	reply.ID = id
	return request, reply
}

func (s *Server) handle(ctx context.Context, client *client, request protocol.Request, reply protocol.Response) protocol.Response {
	var err error
	reply.Result, err = s.dispatch(ctx, client, *request.Method, request.Params)
	if err != nil {
		reply.Result = nil
		if fault, ok := errors.AsType[*protocol.RPCError](err); ok {
			reply.Error = fault
		} else {
			log.Printf("RPC %s: %v", *request.Method, err)
			reply.Error = &protocol.RPCError{Code: -32603, Message: "internal error"}
		}
	} else if reply.Result == nil {
		reply.Result = json.RawMessage("null")
	}
	return reply
}

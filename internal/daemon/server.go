package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

// A Claude turn can carry ten 5 MiB images in one base64-encoded stdio message.
const maxDaemonFrame = 72 * 1024 * 1024

type server struct {
	host    *sessionHost
	awake   awakeLease
	mu      sync.Mutex
	clients map[*peer]struct{}
	wg      sync.WaitGroup
}

type peer struct {
	conn  net.Conn
	out   chan []byte
	done  chan struct{}
	close sync.Once
}

func (p *peer) stop() {
	p.close.Do(func() {
		close(p.done)
		p.conn.Close()
	})
}

func Serve(ctx context.Context, listener net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	s := &server{clients: map[*peer]struct{}{}}
	s.host = &sessionHost{sessions: map[string]*session{}, emit: s.broadcast}
	stop := context.AfterFunc(ctx, func() {
		listener.Close()
		s.mu.Lock()
		for p := range s.clients {
			p.stop()
		}
		s.mu.Unlock()
	})
	defer stop()
	defer func() {
		cancel()
		s.awake.close()
		s.host.shutdown()
		s.wg.Wait()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if ctx.Err() != nil {
			s.mu.Unlock()
			conn.Close()
			return nil
		}
		p := &peer{conn: conn, out: make(chan []byte, 64), done: make(chan struct{})}
		s.clients[p] = struct{}{}
		s.mu.Unlock()
		s.wg.Go(func() { s.handle(p, cancel) })
	}
}

func (s *server) broadcast(event Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	frame, err := json.Marshal(event)
	if err != nil {
		return
	}
	frame = append(frame, '\n')
	for p := range s.clients {
		p.send(frame)
	}
}

func (p *peer) send(frame []byte) {
	select {
	case p.out <- frame:
	case <-p.done:
	default:
		p.stop()
	}
}

func (s *server) handle(p *peer, retire context.CancelFunc) {
	defer func() {
		p.stop()
		s.mu.Lock()
		delete(s.clients, p)
		s.mu.Unlock()
	}()
	go p.write()
	scan := bufio.NewScanner(p.conn)
	scan.Buffer(make([]byte, 16*1024), maxDaemonFrame)
	for scan.Scan() {
		var request struct {
			ID     json.Number
			Method string
			Params json.RawMessage
		}
		if err := json.Unmarshal(scan.Bytes(), &request); err != nil || request.ID == "" || request.Method == "" {
			continue
		}
		result, err := s.dispatch(request.Method, request.Params)
		reply := map[string]any{"id": request.ID}
		if err != nil {
			reply["error"] = err.Error()
		} else {
			reply["result"] = result
		}
		body, err := json.Marshal(reply)
		if err != nil {
			return
		}
		p.send(append(body, '\n'))
		if state, ok := result.(retirement); ok && state.Retired {
			// Match the old daemon: report the retirement before disconnecting clients.
			time.AfterFunc(50*time.Millisecond, retire)
		}
	}
}

func (p *peer) write() {
	defer p.stop()
	for {
		select {
		case <-p.done:
			return
		case frame := <-p.out:
			_ = p.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := p.conn.Write(frame); err != nil {
				return
			}
		}
	}
}

var errParams = errors.New("invalid-params")
var okReply = struct {
	OK bool `json:"ok"`
}{true}

func (s *server) dispatch(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "portsList":
		return s.host.listeningPorts(true)
	case "portsStop":
		ref, err := protocol.ParsePortRef(raw)
		if err != nil {
			return nil, errParams
		}
		return okReply, s.host.stopPort(ref)
	case "info":
		return map[string]any{"version": protocol.AppVersion, "pid": os.Getpid(), "features": []string{"clean-pipe", "helico-go-daemon", "agent-cli-maintenance"}}, nil
	case "list":
		return map[string]any{"sessions": s.host.list()}, nil
	case "retire":
		return s.host.retire(), nil
	case "awakeStatus":
		return s.awake.status(), nil
	case "awakeSet":
		var input struct {
			Active  *bool
			LeaseMS int
		}
		if err := json.Unmarshal(raw, &input); err != nil || input.Active == nil || input.LeaseMS < 10000 || input.LeaseMS > 300000 {
			return nil, errParams
		}
		return s.awake.set(*input.Active, time.Duration(input.LeaseMS)*time.Millisecond), nil
	case "spawn", "spawnPipe", "spawnPipeClean", "spawnCliUpgrade":
		var launch Launch
		if err := json.Unmarshal(raw, &launch); err != nil || launch.Command == "" || launch.Cwd == "" ||
			launch.Args == nil || launch.Env == nil {
			return nil, errParams
		}
		upgrade := method == "spawnCliUpgrade"
		terminal := method == "spawn" || upgrade
		if terminal && !validSize(launch.Cols, launch.Rows) ||
			upgrade && (launch.Agent == "" || len(launch.UpgradeID) != 36 || uuid.Validate(launch.UpgradeID) != nil) ||
			!upgrade && launch.UpgradeID != "" {
			return nil, errParams
		}
		id, err := s.host.spawn(launch, terminal, method == "spawnPipeClean")
		if err != nil {
			return nil, err
		}
		return map[string]string{"sessionId": id}, nil
	case "attach", "release", "write", "resize", "kill":
		var input struct {
			SessionID string
			Data      *string
			Cols      int
			Rows      int
			Force     bool
		}
		if err := json.Unmarshal(raw, &input); err != nil || input.SessionID == "" {
			return nil, errParams
		}
		switch method {
		case "attach":
			return s.host.attach(input.SessionID)
		case "write":
			if input.Data == nil {
				return nil, errParams
			}
			return okReply, s.host.write(input.SessionID, *input.Data)
		case "resize":
			if !validSize(input.Cols, input.Rows) {
				return nil, errParams
			}
			return okReply, s.host.resize(input.SessionID, input.Cols, input.Rows)
		case "kill":
			return okReply, s.host.stopSession(input.SessionID, input.Force, "cancelled")
		case "release":
			return okReply, s.host.release(input.SessionID)
		}
	}
	return nil, errors.New("unknown-method")
}

func validSize(cols, rows int) bool {
	return cols > 0 && cols <= 32767 && rows > 0 && rows <= 32767
}

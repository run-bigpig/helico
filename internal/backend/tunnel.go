package backend

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	tunnelSentinel = "HELICO-TUNNEL 1 "
	tunnelOpen     = 1
	tunnelData     = 2
	tunnelEnd      = 3
	tunnelReset    = 4
	tunnelMaxFrame = 1024 * 1024
)

type TunnelConfig struct {
	Listen  *TunnelListen `json:"listen,omitempty"`
	Dial    *TunnelDial   `json:"dial,omitempty"`
	Connect *bool         `json:"connect,omitempty"`
}

type TunnelListen struct {
	EndpointFile string         `json:"endpointFile,omitempty"`
	Endpoint     map[string]any `json:"endpoint,omitempty"`
}

type TunnelDial struct {
	Port int `json:"port"`
}

type tunnelGreeting struct {
	Port *int `json:"port"`
}

type tunnelKey struct {
	id   uint32
	mine bool
}

type tunnelFrame struct {
	kind int
	key  tunnelKey
	body []byte
}

type tunnelStream struct {
	conn     *net.TCPConn
	readEnd  bool
	writeEnd bool
}

type stdioTunnel struct {
	ctx     context.Context
	out     chan tunnelFrame
	mu      sync.Mutex
	streams map[tunnelKey]*tunnelStream
	nextID  atomic.Uint32
}

func listenTunnel() (*net.TCPListener, error) {
	return net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
}

func readTunnelFrame(reader io.Reader) (tunnelFrame, error) {
	var header [10]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return tunnelFrame{}, err
	}
	kind, opener := int(header[0]), header[1]
	id := binary.BigEndian.Uint32(header[2:6])
	size := binary.BigEndian.Uint32(header[6:])
	if kind < tunnelOpen || kind > tunnelReset || opener > 1 || id == 0 || size > tunnelMaxFrame ||
		kind == tunnelOpen && (opener != 0 || size > 300) || kind >= tunnelEnd && size != 0 {
		return tunnelFrame{}, errors.New("invalid tunnel frame")
	}
	frame := tunnelFrame{kind: kind, key: tunnelKey{id, opener == 1}, body: make([]byte, size)}
	if _, err := io.ReadFull(reader, frame.body); err != nil {
		return tunnelFrame{}, err
	}
	return frame, nil
}

func writeTunnelFrame(writer *bufio.Writer, frame tunnelFrame) error {
	var header [10]byte
	header[0] = byte(frame.kind)
	if !frame.key.mine {
		header[1] = 1
	}
	binary.BigEndian.PutUint32(header[2:6], frame.key.id)
	binary.BigEndian.PutUint32(header[6:], uint32(len(frame.body)))
	if _, err := writer.Write(header[:]); err != nil {
		return err
	}
	if _, err := writer.Write(frame.body); err != nil {
		return err
	}
	return writer.Flush()
}

func (t *stdioTunnel) send(frame tunnelFrame) {
	select {
	case t.out <- frame:
	case <-t.ctx.Done():
	}
}

func (t *stdioTunnel) add(key tunnelKey, conn *net.TCPConn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil || len(t.streams) >= 256 || t.streams[key] != nil {
		return false
	}
	t.streams[key] = &tunnelStream{conn: conn}
	return true
}

func (t *stdioTunnel) stream(key tunnelKey) *net.TCPConn {
	t.mu.Lock()
	defer t.mu.Unlock()
	if stream := t.streams[key]; stream != nil && !stream.writeEnd {
		return stream.conn
	}
	return nil
}

func (t *stdioTunnel) end(key tunnelKey, read, reset bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	stream := t.streams[key]
	if stream == nil {
		return false
	}
	if read {
		stream.readEnd = true
	} else if !reset && !stream.writeEnd {
		stream.writeEnd = true
		_ = stream.conn.CloseWrite()
	}
	if reset {
		_ = stream.conn.SetLinger(0)
	}
	if reset || stream.readEnd && stream.writeEnd {
		delete(t.streams, key)
		_ = stream.conn.Close()
	}
	return true
}

func (t *stdioTunnel) copySocket(key tunnelKey, conn *net.TCPConn) {
	buf := make([]byte, 64*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			t.send(tunnelFrame{tunnelData, key, append([]byte(nil), buf[:n]...)})
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			if t.end(key, true, false) {
				t.send(tunnelFrame{kind: tunnelEnd, key: key})
			}
		} else if t.end(key, true, true) {
			t.send(tunnelFrame{kind: tunnelReset, key: key})
		}
		return
	}
}

func (t *stdioTunnel) offer(listener *net.TCPListener, target string) {
	for {
		conn, err := listener.AcceptTCP()
		if err != nil {
			return
		}
		if !t.open(conn, target) {
			_ = conn.Close()
		}
	}
}

func (t *stdioTunnel) open(conn *net.TCPConn, target string) bool {
	id := t.nextID.Add(1)
	if id == 0 {
		id = t.nextID.Add(1)
	}
	key := tunnelKey{id, true}
	if !t.add(key, conn) {
		return false
	}
	t.send(tunnelFrame{tunnelOpen, key, []byte(target)})
	go t.copySocket(key, conn)
	return true
}

func tunnelDialAddress(target, fixedTarget string, fixedPort int, connects bool) string {
	if target == fixedTarget && fixedPort != 0 {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(fixedPort))
	}
	if !connects {
		return ""
	}
	value, prefixed := strings.CutPrefix(target, "connect:")
	portText, host, found := strings.Cut(value, ":")
	port, err := strconv.ParseUint(portText, 10, 16)
	if !prefixed || !found || err != nil || port == 0 || len(host) > 255 || host == "" || strings.ContainsAny(host, "\x00\r\n") {
		return ""
	}
	return net.JoinHostPort(host, strconv.FormatUint(port, 10))
}

func (t *stdioTunnel) receive(frame tunnelFrame, target string, port int, connects bool) {
	switch frame.kind {
	case tunnelOpen:
		address := tunnelDialAddress(string(frame.body), target, port, connects)
		if address != "" {
			dialer := net.Dialer{Timeout: 5 * time.Second}
			conn, err := dialer.DialContext(t.ctx, "tcp", address)
			if err == nil {
				tcp := conn.(*net.TCPConn)
				if t.add(frame.key, tcp) {
					go t.copySocket(frame.key, tcp)
					return
				}
				_ = tcp.Close()
			}
		}
		t.send(tunnelFrame{kind: tunnelReset, key: frame.key})
	case tunnelData:
		if conn := t.stream(frame.key); conn != nil {
			if _, err := conn.Write(frame.body); err != nil && t.end(frame.key, false, true) {
				t.send(tunnelFrame{kind: tunnelReset, key: frame.key})
			}
		}
	case tunnelEnd:
		t.end(frame.key, false, false)
	case tunnelReset:
		t.end(frame.key, false, true)
	}
}

func runTunnel(ctx context.Context, reader *bufio.Reader, input io.ReadCloser, output io.WriteCloser,
	listener *net.TCPListener, offer, target string, port int, connects bool, started chan<- *stdioTunnel) error {
	ctx, cancel := context.WithCancel(ctx)
	t := &stdioTunnel{ctx: ctx, out: make(chan tunnelFrame, 32), streams: make(map[tunnelKey]*tunnelStream)}
	cleanup := sync.OnceFunc(func() {
		if listener != nil {
			_ = listener.Close()
		}
		t.mu.Lock()
		for _, stream := range t.streams {
			_ = stream.conn.Close()
		}
		clear(t.streams)
		t.mu.Unlock()
		_ = input.Close()
		_ = output.Close()
	})
	stop := context.AfterFunc(ctx, cleanup)
	defer func() {
		cancel()
		stop()
		cleanup()
	}()
	if listener != nil {
		go t.offer(listener, offer)
	}
	if started != nil {
		started <- t
	}
	closed := make(chan error, 1)
	go func() {
		writer := bufio.NewWriter(output)
		for {
			select {
			case <-ctx.Done():
				return
			case next := <-t.out:
				if err := writeTunnelFrame(writer, next); err != nil {
					closed <- err
					cancel()
					return
				}
			}
		}
	}()
	for {
		frame, err := readTunnelFrame(reader)
		if err == nil {
			t.receive(frame, target, port, connects)
			continue
		}
		select {
		case writeErr := <-closed:
			return writeErr
		default:
		}
		if err == io.EOF || ctx.Err() != nil {
			return nil
		}
		return err
	}
}

// ServeTunnel runs the Linux helper side of the original stdio tunnel protocol.
func ServeTunnel(ctx context.Context, input io.ReadCloser, output io.WriteCloser) error {
	stop := context.AfterFunc(ctx, func() { _ = input.Close() })
	defer stop()
	reader := bufio.NewReaderSize(input, 64*1024)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("tunnel configuration: %w", err)
	}
	config, err := parseTunnelConfig(line)
	if err != nil {
		return err
	}
	var listener *net.TCPListener
	greeting := tunnelGreeting{}
	if config.Listen != nil {
		listener, err = listenTunnel()
		if err != nil {
			return err
		}
		defer listener.Close()
		port := listener.Addr().(*net.TCPAddr).Port
		greeting.Port = &port
	}
	body, err := json.Marshal(greeting)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(output, tunnelSentinel+string(body)+"\n"); err != nil {
		return err
	}
	if config.Listen != nil && config.Listen.EndpointFile != "" {
		unpublish, err := publishTunnelEndpoint(config.Listen, listener.Addr().(*net.TCPAddr).Port)
		if err != nil {
			return err
		}
		defer unpublish()
	}
	var port int
	if config.Dial != nil {
		port = config.Dial.Port
	}
	return runTunnel(ctx, reader, input, output, listener, "app", "helper", port, config.Connect != nil, nil)
}

func parseTunnelConfig(line []byte) (TunnelConfig, error) {
	var config TunnelConfig
	invalid := errors.New("invalid tunnel configuration")
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &config) != nil || json.Unmarshal(line, &fields) != nil || fields == nil ||
		config.Listen == nil && config.Dial == nil && config.Connect == nil ||
		config.Dial != nil && (config.Dial.Port < 1 || config.Dial.Port > 65535) ||
		config.Connect != nil && !*config.Connect {
		return config, invalid
	}
	for _, field := range []string{"listen", "dial", "connect"} {
		if string(fields[field]) == "null" {
			return config, invalid
		}
	}
	if config.Listen == nil {
		return config, nil
	}
	var listen map[string]json.RawMessage
	_ = json.Unmarshal(fields["listen"], &listen)
	_, hasFile := listen["endpointFile"]
	_, hasEndpoint := listen["endpoint"]
	if hasFile != hasEndpoint || hasFile && (!strings.HasPrefix(config.Listen.EndpointFile, "/") || config.Listen.Endpoint == nil) {
		return config, invalid
	}
	return config, nil
}

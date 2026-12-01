package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

type TunnelLink struct {
	LocalPort  int
	RemotePort int
	Done       <-chan error
	cancel     context.CancelFunc
	tunnel     *stdioTunnel
	connects   bool
}

func (l *TunnelLink) Close() { l.cancel() }

func (l *TunnelLink) connect(conn *net.TCPConn, host string, port uint16) bool {
	return l.connects && l.tunnel.open(conn, "connect:"+strconv.Itoa(int(port))+":"+host)
}

// ConnectTunnel runs the desktop side over a helper's stdout and stdin.
func ConnectTunnel(ctx context.Context, input io.ReadCloser, output io.WriteCloser, config TunnelConfig, appPort int) (*TunnelLink, error) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() {
		_ = input.Close()
		_ = output.Close()
	})
	accepted := false
	defer func() {
		if !accepted {
			cancel()
		}
	}()
	if config.Listen != nil && (appPort < 1 || appPort > 65535) {
		return nil, errors.New("tunnel requires a local app port")
	}
	if err := json.NewEncoder(output).Encode(config); err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(input, 512)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("tunnel handshake: %w", err)
	}
	address, ok := strings.CutPrefix(strings.TrimSpace(string(line)), tunnelSentinel)
	if !ok {
		return nil, errors.New("invalid tunnel greeting")
	}
	var remotePort int
	var greeting tunnelGreeting
	if err := json.Unmarshal([]byte(address), &greeting); err != nil {
		return nil, errors.New("invalid tunnel greeting")
	}
	if greeting.Port != nil {
		if *greeting.Port < 1 || *greeting.Port > 65535 {
			return nil, errors.New("invalid tunnel port")
		}
		remotePort = *greeting.Port
	}
	if (config.Listen != nil) != (remotePort != 0) {
		return nil, errors.New("unexpected tunnel port")
	}
	var listener *net.TCPListener
	var localPort int
	if config.Dial != nil {
		listener, err = listenTunnel()
		if err != nil {
			return nil, err
		}
		localPort = listener.Addr().(*net.TCPAddr).Port
	}
	result := make(chan error, 1)
	started := make(chan *stdioTunnel, 1)
	go func() {
		defer close(result)
		defer cancel()
		result <- runTunnel(ctx, reader, input, output, listener, "helper", "app", appPort, false, started)
	}()
	accepted = true
	stop()
	return &TunnelLink{LocalPort: localPort, RemotePort: remotePort, Done: result, cancel: cancel,
		tunnel: <-started, connects: config.Connect != nil && *config.Connect}, nil
}

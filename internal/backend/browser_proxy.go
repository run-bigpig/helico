package backend

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

func (b *DesktopBackend) BrowserProxy() (string, error) {
	b.initialize()
	if b.remote == nil || b.remote.location.Kind != "ssh" {
		return "", nil
	}
	listener, err := listenTunnel()
	if err != nil {
		return "", err
	}
	context.AfterFunc(b.lifetime, func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.AcceptTCP()
			if err != nil {
				return
			}
			go func() {
				host, port, err := socksDestination(conn)
				if err == nil {
					b.remoteMu.Lock()
					link := b.remote.link
					b.remoteMu.Unlock()
					if link != nil && link.connect(conn, host, port) {
						return
					}
				}
				_ = conn.Close()
			}()
		}
	}()
	return "socks5://" + listener.Addr().String(), nil
}

// Chromium uses the no-authentication SOCKS5 CONNECT command on the local listener.
func socksDestination(conn *net.TCPConn) (string, uint16, error) {
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	read := func(length int) ([]byte, error) {
		data := make([]byte, length)
		_, err := io.ReadFull(conn, data)
		return data, err
	}
	invalid := errors.New("invalid browser proxy request")
	greeting, err := read(2)
	if err != nil || greeting[0] != 5 || greeting[1] == 0 {
		return "", 0, invalid
	}
	methods, err := read(int(greeting[1]))
	if err != nil {
		return "", 0, err
	}
	accepted := false
	for _, method := range methods {
		accepted = accepted || method == 0
	}
	if !accepted {
		_, _ = conn.Write([]byte{5, 255})
		return "", 0, invalid
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return "", 0, err
	}
	request, err := read(4)
	if err != nil || request[0] != 5 || request[1] != 1 || request[2] != 0 {
		return "", 0, invalid
	}
	length := 0
	switch request[3] {
	case 1:
		length = 4
	case 3:
		size, err := read(1)
		if err != nil || size[0] == 0 {
			return "", 0, invalid
		}
		length = int(size[0])
	case 4:
		length = 16
	default:
		return "", 0, invalid
	}
	raw, err := read(length + 2)
	if err != nil {
		return "", 0, err
	}
	host, port := string(raw[:length]), binary.BigEndian.Uint16(raw[length:])
	if port == 0 {
		return "", 0, invalid
	}
	if request[3] != 3 {
		host = net.IP(raw[:length]).String()
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return "", 0, err
	}
	return host, port, conn.SetDeadline(time.Time{})
}

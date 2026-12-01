//go:build linux || darwin

package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func Endpoint(home string) string {
	home = absHome(home)
	name := endpointName()
	path := filepath.Join(home, name+".sock")
	if len(path) > 100 {
		return filepath.Join(os.TempDir(), "helico-"+name+"-"+shortHomeHash(home)+".sock")
	}
	return path
}

func Listen(home string) (net.Listener, error) {
	path := Endpoint(home)
	if file, err := os.Lstat(path); err == nil {
		info, ok := file.Sys().(*syscall.Stat_t)
		if !ok || int(info.Uid) != os.Getuid() || file.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("daemon endpoint is not an owned socket")
		}
		conn, err := net.DialTimeout("unix", path, 300*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil, errors.New("a daemon already owns this endpoint")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func DialContext(ctx context.Context, home string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", Endpoint(home))
}

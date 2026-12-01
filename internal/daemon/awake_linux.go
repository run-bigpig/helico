package daemon

import (
	"context"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func startAwakeAssertion() (*awakeAssertion, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	bus, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer bus.Close()

	var fd dbus.UnixFD
	manager := bus.Object("org.freedesktop.login1", "/org/freedesktop/login1")
	err = manager.CallWithContext(ctx, "org.freedesktop.login1.Manager.Inhibit", 0,
		"sleep:handle-lid-switch", "helico", "helico agent is working", "block").Store(&fd)
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(int(fd))
	// logind keeps the inhibition active while this file descriptor is open.
	file := os.NewFile(uintptr(fd), "logind sleep inhibitor")
	return &awakeAssertion{release: func() { file.Close() }}, nil
}

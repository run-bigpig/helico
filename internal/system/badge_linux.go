package system

import (
	"github.com/godbus/dbus/v5"

	"helico/internal/protocol"
)

func setLauncherBadge(count int) {
	// Launchers associate updates with the sender and can discard them when
	// that sender leaves the session bus. Keep the process-wide connection.
	conn, err := dbus.SessionBus()
	if err != nil {
		return
	}
	_ = conn.Emit("/dev/helico/desktop", "com.canonical.Unity.LauncherEntry.Update", "application://"+protocol.DesktopID, map[string]dbus.Variant{
		"count": dbus.MakeVariant(int64(count)), "count-visible": dbus.MakeVariant(count > 0),
	})
}

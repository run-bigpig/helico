package system

import (
	"golang.org/x/sys/windows/registry"

	"helico/internal/protocol"
)

func setNotificationDisplayName() error {
	// Wails registers the sender with its application name. The Start menu
	// and notification settings use the separate Windows display name.
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\AppUserModelId\`+protocol.DesktopID, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue("DisplayName", protocol.DesktopName)
}

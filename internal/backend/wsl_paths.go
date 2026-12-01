package backend

import (
	"path"
	"regexp"
	"strings"
)

var (
	wslSharePath  = regexp.MustCompile(`(?i)^(?:[\\/]{2}\?[\\/]UNC[\\/]|[\\/]{2})(?:wsl\.localhost|wsl\$)[\\/]+([^\\/]+)(?:[\\/]+(.*))?$`)
	wslDrivePath  = regexp.MustCompile(`^(?:\\\\\?\\)?([A-Za-z]):[\\/](.*)$`)
	wslDriveMount = regexp.MustCompile(`(?i)^/mnt/([A-Za-z])(?:/(.*))?$`)
)

// LinuxPathForWSL maps a local Windows drive or this distro's UNC share to its Linux path.
func LinuxPathForWSL(distro, windowsPath string) string {
	if strings.ContainsRune(windowsPath, 0) {
		return ""
	}
	if share := wslSharePath.FindStringSubmatch(windowsPath); share != nil {
		if !strings.EqualFold(share[1], distro) {
			return ""
		}
		return path.Clean("/" + strings.ReplaceAll(share[2], `\`, "/"))
	}
	if drive := wslDrivePath.FindStringSubmatch(windowsPath); drive != nil {
		rest := path.Clean("/" + strings.ReplaceAll(drive[2], `\`, "/"))
		return path.Clean("/mnt/" + strings.ToLower(drive[1]) + rest)
	}
	return ""
}

// WindowsPathForWSL maps a Linux path to a Windows drive or the distro's UNC share.
func WindowsPathForWSL(distro, linuxPath string) string {
	if !strings.HasPrefix(linuxPath, "/") || strings.ContainsRune(linuxPath, 0) {
		return ""
	}
	clean := path.Clean(linuxPath)
	if strings.ContainsAny(clean, `\:*?"<>|`) {
		return ""
	}
	if drive := wslDriveMount.FindStringSubmatch(clean); drive != nil {
		return strings.ToUpper(drive[1]) + `:\` + strings.ReplaceAll(drive[2], "/", `\`)
	}
	return `\\wsl.localhost\` + distro + strings.ReplaceAll(clean, "/", `\`)
}

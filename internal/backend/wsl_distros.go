package backend

import (
	"context"
	"encoding/binary"
	"errors"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"

	"helico/internal/process"
)

type WSLDistro struct {
	Name      string `json:"name"`
	Version   int    `json:"version"`
	IsDefault bool   `json:"isDefault"`
}

var wslDistroRow = regexp.MustCompile(`^\s*(\*)?\s*(\S+)\s+(.+?)\s+([12])\s*$`)

func decodeWSLList(raw []byte) string {
	// wsl.exe writes UTF-16LE to a pipe. Some Windows versions use UTF-8 for error messages.
	if len(raw) >= 2 && (raw[0] == 0xff && raw[1] == 0xfe || raw[1] == 0) {
		units := make([]uint16, len(raw)/2)
		for index := range units {
			units[index] = binary.LittleEndian.Uint16(raw[2*index:])
		}
		if units[0] == 0xfeff {
			units = units[1:]
		}
		return string(utf16.Decode(units))
	}
	return string(raw)
}

func parseWSLDistros(raw []byte) []WSLDistro {
	distros := []WSLDistro{}
	for line := range strings.SplitSeq(decodeWSLList(raw), "\n") {
		match := wslDistroRow.FindStringSubmatch(strings.ReplaceAll(line, "\x00", ""))
		if match == nil || strings.EqualFold(match[2], "docker-desktop") || strings.EqualFold(match[2], "docker-desktop-data") {
			continue
		}
		distros = append(distros, WSLDistro{Name: match[2], Version: int(match[4][0] - '0'), IsDefault: match[1] == "*"})
	}
	return distros
}

func ListWSLDistros(ctx context.Context) ([]WSLDistro, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("WSL requires Windows")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, windowsSystemCommand("wsl.exe"), "--list", "--verbose")
	process.HideConsole(command)
	command.WaitDelay = time.Second
	raw, err := command.Output()
	if err != nil {
		return nil, err
	}
	return parseWSLDistros(raw), nil
}

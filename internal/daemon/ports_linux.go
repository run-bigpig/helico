package daemon

import (
	"bufio"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func procPath(pid int, entry string) string {
	return filepath.Join("/proc", strconv.Itoa(pid), entry)
}

func procPortProcess(pid int) portProcess {
	data, err := os.ReadFile(procPath(pid, "stat"))
	if err != nil {
		return portProcess{}
	}
	stat := string(data)
	first, last := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if first < 0 || last <= first {
		return portProcess{}
	}
	fields := strings.Fields(stat[last+1:])
	if len(fields) < 20 {
		return portProcess{}
	}
	parent, parentErr := strconv.Atoi(fields[1])
	start, startErr := strconv.ParseUint(fields[19], 10, 64)
	if parentErr != nil || startErr != nil {
		return portProcess{}
	}
	return portProcess{pid: pid, parent: parent, start: start, command: stat[first+1 : last]}
}

func portProcessStart(pid int) uint64 { return procPortProcess(pid).start }

func procTCPEndpoints(name string, endpoints map[string]portListener) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 10 || fields[3] != "0A" || fields[9] == "0" {
			continue
		}
		address, portHex, found := strings.Cut(fields[1], ":")
		port, err := strconv.ParseUint(portHex, 16, 16)
		ip := procTCPAddress(address)
		if found && err == nil && port > 0 && ip.IsValid() {
			endpoints[fields[9]] = portListener{port: int(port), address: ip.String()}
		}
	}
	return lines.Err()
}

func procTCPAddress(text string) netip.Addr {
	if len(text) != 8 && len(text) != 32 {
		return netip.Addr{}
	}
	var bytes [16]byte
	for i := 0; i < len(text)/2; i += 4 {
		word, err := strconv.ParseUint(text[i*2:i*2+8], 16, 32)
		if err != nil {
			return netip.Addr{}
		}
		binary.NativeEndian.PutUint32(bytes[i:i+4], uint32(word))
	}
	ip, _ := netip.AddrFromSlice(bytes[:len(text)/2])
	return ip
}

func listeningProcesses() ([]portListener, map[int]portProcess, error) {
	endpoints := make(map[string]portListener)
	if err := procTCPEndpoints("/proc/net/tcp", endpoints); err != nil {
		return nil, nil, err
	}
	if err := procTCPEndpoints("/proc/net/tcp6", endpoints); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, nil, err
	}
	processes := make(map[int]portProcess)
	var listeners []portListener
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		process := procPortProcess(pid)
		if process.pid == 0 {
			continue
		}
		processes[pid] = process
		folder := procPath(pid, "fd")
		files, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		for _, file := range files {
			target, err := os.Readlink(filepath.Join(folder, file.Name()))
			if err != nil || !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
				continue
			}
			if listener, ok := endpoints[target[len("socket:["):len(target)-1]]; ok {
				listener.pid = pid
				listeners = append(listeners, listener)
			}
		}
	}
	return listeners, processes, nil
}

func portOwners(pids map[int]struct{}) map[int]string {
	owners := make(map[int]string)
	for pid := range pids {
		data, err := os.ReadFile(procPath(pid, "environ"))
		if err != nil {
			continue
		}
		for entry := range strings.SplitSeq(string(data), "\x00") {
			if value, found := strings.CutPrefix(entry, processOwnerEnv+"="); found {
				owners[pid] = value
				break
			}
		}
	}
	return owners
}

func portFolders(pids map[int]struct{}) map[int]string {
	folders := make(map[int]string)
	for pid := range pids {
		if folder, err := os.Readlink(procPath(pid, "cwd")); err == nil {
			folders[pid] = folder
		}
	}
	return folders
}

func stopPortProcess(pid int, startedAt string) error {
	// A pidfd keeps the signal tied to this process even if the PID is reused.
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return errPortChanged
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	start := portProcessStart(pid)
	if start == 0 || strconv.FormatUint(start, 10) != startedAt {
		return errPortChanged
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); errors.Is(err, unix.ESRCH) {
		return errPortChanged
	} else {
		return err
	}
}

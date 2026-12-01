package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func darwinProcessStart(process *unix.KinfoProc) uint64 {
	start := process.Proc.P_starttime
	return uint64(start.Sec)*1_000_000 + uint64(start.Usec)
}

func portProcessStart(pid int) uint64 {
	process, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(process.Proc.P_pid) != pid {
		return 0
	}
	return darwinProcessStart(process)
}

func portCommand(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Env = append(os.Environ(), "LC_ALL=C")
	return command.Output()
}

func listeningProcesses() ([]portListener, map[int]portProcess, error) {
	output, err := portCommand("/usr/sbin/lsof", "-nP", "-a", "-iTCP", "-sTCP:LISTEN", "-Fptn")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(exit.Stderr) != 0 {
			return nil, nil, err
		}
	}
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, nil, err
	}
	processes := make(map[int]portProcess, len(all))
	for _, process := range all {
		pid := int(process.Proc.P_pid)
		processes[pid] = portProcess{pid: pid, parent: int(process.Eproc.Ppid), start: darwinProcessStart(&process),
			command: unix.ByteSliceToString(process.Proc.P_comm[:])}
	}
	var listeners []portListener
	pid, ipv6 := 0, false
	for line := range strings.SplitSeq(string(output), "\n") {
		if line == "" {
			continue
		}
		value := line[1:]
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(value)
			ipv6 = false
		case 't':
			ipv6 = value == "IPv6"
		case 'n':
			address, portText, err := net.SplitHostPort(value)
			port, parseErr := strconv.Atoi(portText)
			if pid > 0 && err == nil && parseErr == nil && address != "" && port >= 1 && port <= 65535 {
				if ipv6 && address == "*" {
					address = "::"
				}
				listeners = append(listeners, portListener{pid: pid, port: port, address: address})
			}
		}
	}
	return listeners, processes, nil
}

func portPIDList(pids map[int]struct{}) string {
	ids := make([]string, 0, len(pids))
	for pid := range pids {
		ids = append(ids, strconv.Itoa(pid))
	}
	return strings.Join(ids, ",")
}

func portOwners(pids map[int]struct{}) map[int]string {
	if len(pids) == 0 {
		return nil
	}
	output, _ := portCommand("/bin/ps", "-E", "-ww", "-o", "pid=,command=", "-p", portPIDList(pids))
	owners := make(map[int]string)
	for line := range strings.SplitSeq(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		for _, field := range fields[1:] {
			if owner, found := strings.CutPrefix(field, processOwnerEnv+"="); found {
				owners[pid] = owner
			}
		}
	}
	return owners
}

func portFolders(pids map[int]struct{}) map[int]string {
	if len(pids) == 0 {
		return nil
	}
	output, _ := portCommand("/usr/sbin/lsof", "-a", "-d", "cwd", "-Fpn", "-p", portPIDList(pids))
	folders := make(map[int]string)
	pid := 0
	for line := range strings.SplitSeq(string(output), "\n") {
		if strings.HasPrefix(line, "p") {
			pid, _ = strconv.Atoi(line[1:])
		} else if pid > 0 && strings.HasPrefix(line, "n/") {
			folders[pid] = line[1:]
		}
	}
	return folders
}

func stopPortProcess(pid int, startedAt string) error {
	start := portProcessStart(pid)
	if start == 0 || strconv.FormatUint(start, 10) != startedAt {
		return errPortChanged
	}
	if err := unix.Kill(pid, unix.SIGTERM); errors.Is(err, unix.ESRCH) {
		return errPortChanged
	} else {
		return err
	}
}

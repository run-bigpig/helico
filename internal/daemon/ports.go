package daemon

import (
	"cmp"
	"errors"
	"slices"
	"strconv"

	"helico/internal/protocol"
)

var errPortChanged = errors.New("port-process-changed")
var errPortProtected = errors.New("port-process-protected")

type portProcess struct {
	pid, parent int
	start       uint64
	command     string
}

type portListener struct {
	pid, port int
	address   string
}

type portSession struct {
	id          string
	start       uint64
	canStopRoot bool
}

func (h *sessionHost) portSessions() map[int]portSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	active := make(map[int]portSession, len(h.sessions))
	for _, entry := range h.sessions {
		if !entry.info.Exited && entry.process.start != 0 {
			active[entry.process.pid] = portSession{entry.info.SessionID, entry.process.start, entry.info.IO == "pty"}
		}
	}
	return active
}

func listenerSession(process portProcess, processes map[int]portProcess, roots map[int]portSession) (portProcess, portSession) {
	for remaining := len(processes); remaining > 0 && process.pid != 0; remaining-- {
		if root, ok := roots[process.pid]; ok && root.start == process.start {
			return process, root
		}
		parent, found := processes[process.parent]
		if !found || parent.start > process.start || parent.pid == process.pid {
			break
		}
		// Equal timestamps can occur for a fork on the same clock tick. A visited
		// count bounds the walk even if a changing snapshot contains a cycle.
		process = parent
	}
	return portProcess{}, portSession{}
}

func (h *sessionHost) listeningPorts(includeFolders bool) ([]protocol.HostedPort, error) {
	listeners, processes, err := listeningProcesses()
	if err != nil {
		return nil, err
	}
	roots := h.portSessions()
	ports := make([]protocol.HostedPort, 0)
	seen := make(map[portListener]bool)
	strays := make(map[int]struct{})
	for _, listener := range listeners {
		identity, exists := processes[listener.pid]
		if !exists || seen[listener] {
			continue
		}
		seen[listener] = true
		ancestor, session := listenerSession(identity, processes, roots)
		if session.id == "" {
			strays[listener.pid] = struct{}{}
		}
		ports = append(ports, protocol.HostedPort{
			PortRef: protocol.PortRef{SessionID: session.id, PID: listener.pid, StartedAt: strconv.FormatUint(identity.start, 10),
				Port: listener.port, Address: listener.address},
			Command: identity.command, CanStop: ancestor.pid != listener.pid || session.canStopRoot,
		})
	}
	owners := portOwners(strays)
	owned := ports[:0]
	for _, port := range ports {
		if port.SessionID == "" {
			port.Owner = owners[port.PID]
			if port.Owner == "" {
				continue
			}
		}
		owned = append(owned, port)
	}
	if includeFolders {
		pids := make(map[int]struct{})
		for _, port := range owned {
			pids[port.PID] = struct{}{}
		}
		folders := portFolders(pids)
		for i := range owned {
			if cwd := folders[owned[i].PID]; cwd != "" {
				owned[i].Cwd = &cwd
			}
		}
	}
	slices.SortFunc(owned, func(a, b protocol.HostedPort) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.PID, b.PID), cmp.Compare(a.Address, b.Address))
	})
	return owned, nil
}

func (h *sessionHost) stopPort(ref protocol.PortRef) error {
	ports, err := h.listeningPorts(false)
	if err != nil {
		return err
	}
	for _, port := range ports {
		if port.PortRef == ref {
			if !port.CanStop {
				return errPortProtected
			}
			return stopPortProcess(ref.PID, ref.StartedAt)
		}
	}
	return errPortChanged
}

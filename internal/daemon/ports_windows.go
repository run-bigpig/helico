package daemon

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func windowsProcessStart(process windows.Handle) uint64 {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(process, &creation, &exit, &kernel, &user); err != nil || exit != (windows.Filetime{}) {
		return 0
	}
	return uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime)
}

func portProcessStart(pid int) uint64 {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(process)
	return windowsProcessStart(process)
}

func windowsTCPListeners(family int) ([]portListener, error) {
	const tcpTableOwnerPIDListener = 3
	var buffer []byte
	var size uint32
	for {
		var destination *byte
		if len(buffer) != 0 {
			destination = &buffer[0]
		}
		code, _, _ := getExtendedTCPTable.Call(uintptr(unsafe.Pointer(destination)), uintptr(unsafe.Pointer(&size)),
			0, uintptr(family), tcpTableOwnerPIDListener, 0)
		if code == 0 {
			break
		}
		if code != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, fmt.Errorf("read TCP listeners: %w", syscall.Errno(code))
		}
		buffer = make([]byte, size)
	}
	if len(buffer) < 4 {
		return nil, errors.New("missing TCP listener count")
	}
	count := int(binary.LittleEndian.Uint32(buffer))
	rowSize := 24
	if family == windows.AF_INET6 {
		rowSize = 56
	}
	if count > (len(buffer)-4)/rowSize {
		return nil, errors.New("incomplete TCP listener table")
	}
	listeners := make([]portListener, 0, count)
	for i := range count {
		row := buffer[4+i*rowSize : 4+(i+1)*rowSize]
		address, portOffset, pidOffset := netip.AddrFrom4([4]byte(row[4:8])), 8, 20
		if family == windows.AF_INET6 {
			address, portOffset, pidOffset = netip.AddrFrom16([16]byte(row[:16])), 20, 52
			if scope := binary.LittleEndian.Uint32(row[16:20]); scope != 0 {
				address = address.WithZone(strconv.FormatUint(uint64(scope), 10))
			}
		}
		pid, port := int(binary.LittleEndian.Uint32(row[pidOffset:])), int(binary.BigEndian.Uint16(row[portOffset:]))
		if pid > 0 && port > 0 {
			listeners = append(listeners, portListener{pid: pid, port: port, address: address.String()})
		}
	}
	return listeners, nil
}

func listeningProcesses() ([]portListener, map[int]portProcess, error) {
	listeners, err := windowsTCPListeners(windows.AF_INET)
	if err != nil {
		return nil, nil, err
	}
	ipv6, err := windowsTCPListeners(windows.AF_INET6)
	if err != nil {
		return nil, nil, err
	}
	listeners = append(listeners, ipv6...)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, nil, err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	processes := make(map[int]portProcess)
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		pid := int(entry.ProcessID)
		if start := portProcessStart(pid); start != 0 {
			processes[pid] = portProcess{pid: pid, parent: int(entry.ParentProcessID), start: start,
				command: windows.UTF16ToString(entry.ExeFile[:])}
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, nil, err
	}
	return listeners, processes, nil
}

func portOwners(map[int]struct{}) map[int]string  { return nil }
func portFolders(map[int]struct{}) map[int]string { return nil }

func stopPortProcess(pid int, startedAt string) error {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return errPortChanged
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	start := windowsProcessStart(process)
	if start == 0 || strconv.FormatUint(start, 10) != startedAt {
		return errPortChanged
	}
	if err := windows.TerminateProcess(process, 1); err != nil {
		if windowsProcessStart(process) == 0 {
			return errPortChanged
		}
		return err
	}
	return nil
}

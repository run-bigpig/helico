package mcp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/gofrs/flock"
	"golang.org/x/sys/windows"

	"helico/internal/privatejson"
	"helico/internal/protocol"
)

var createDSHRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

const dshDirectorySecurity windows.SECURITY_INFORMATION = windows.DACL_SECURITY_INFORMATION | windows.LABEL_SECURITY_INFORMATION

type dshWindowsGrant struct {
	Path, SID, Label string
	Volume           uint32
	File             uint64
}

func dshSandboxCommand(ctx context.Context, scope protocol.DSHCommandScope, program string, args []string, environment map[string]string) (*exec.Cmd, func() error, error) {
	var cleanups []func() error
	cleanup := func() error {
		var err error
		for i := len(cleanups) - 1; i >= 0; i-- {
			err = errors.Join(err, cleanups[i]())
		}
		return err
	}
	fail := func(err error) (*exec.Cmd, func() error, error) {
		return nil, nil, errors.Join(err, cleanup())
	}
	var capabilities []*windows.SID
	if scope.Mode == "workspace-write" {
		tempBase, err := filepath.EvalSymlinks(os.TempDir())
		if err != nil {
			return fail(err)
		}
		if relative, err := filepath.Rel(scope.Root, tempBase); err == nil && filepath.IsLocal(relative) {
			return fail(errors.New("DSH sandbox temporary files must be outside the writable project root"))
		}
		lock := flock.New(filepath.Join(tempBase, "helico-dsh-windows-acl.lock"))
		locked, err := lock.TryLockContext(ctx, 50*time.Millisecond)
		if err != nil || !locked {
			return fail(errors.Join(errors.New("could not lock Windows DSH workspace permissions"), err, lock.Close()))
		}
		cleanups = append(cleanups, lock.Close)
		journal := filepath.Join(tempBase, "helico-dsh-windows-acl.json")
		if err := recoverDSHWindowsGrant(journal); err != nil {
			return fail(fmt.Errorf("restore an interrupted Windows DSH grant: %w", err))
		}
		if err := checkDSHHardLinks(ctx, scope.Root); err != nil {
			return fail(err)
		}

		temporary, err := os.MkdirTemp(tempBase, "helico-dsh-command-")
		if err != nil {
			return fail(err)
		}
		cleanups = append(cleanups, func() error { return os.RemoveAll(temporary) })
		for _, dir := range []string{scope.Root, temporary} {
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			capability, err := newDSHWriteSID()
			if err != nil {
				return fail(err)
			}
			recovery := ""
			if dir == scope.Root {
				recovery = journal
			}
			revoke, err := grantDSHDirectory(dir, capability, recovery)
			if err != nil {
				return fail(fmt.Errorf("prepare Windows DSH directory %q: %w", dir, err))
			}
			cleanups = append(cleanups, revoke)
			capabilities = append(capabilities, capability)
		}
		environment["TEMP"], environment["TMP"] = temporary, temporary
		environment["TMPDIR"] = temporary
	}
	token, err := dshWindowsToken(capabilities)
	if err != nil {
		return fail(fmt.Errorf("prepare Windows DSH restricted token: %w", err))
	}
	cleanups = append(cleanups, token.Close)
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
	return cmd, cleanup, nil
}

func newDSHWriteSID() (*windows.SID, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return windows.StringToSid(fmt.Sprintf("S-1-5-21-%d-%d-%d-%d",
		binary.LittleEndian.Uint32(id[0:4]), binary.LittleEndian.Uint32(id[4:8]),
		binary.LittleEndian.Uint32(id[8:12]), binary.LittleEndian.Uint32(id[12:16])))
}

func dshWindowsToken(capabilities []*windows.SID) (windows.Token, error) {
	var original windows.Token
	access := uint32(windows.TOKEN_QUERY | windows.TOKEN_DUPLICATE | windows.TOKEN_ADJUST_DEFAULT | windows.TOKEN_ASSIGN_PRIMARY)
	if err := windows.OpenProcessToken(windows.CurrentProcess(), access, &original); err != nil {
		return 0, err
	}
	defer original.Close()
	groups, err := original.GetTokenGroups()
	if err != nil {
		return 0, err
	}
	var logon *windows.SID
	for _, group := range groups.AllGroups() {
		if group.Attributes&windows.SE_GROUP_LOGON_ID == windows.SE_GROUP_LOGON_ID {
			logon = group.Sid
			break
		}
	}
	if logon == nil {
		return 0, errors.New("the current Windows token has no logon SID")
	}
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return 0, err
	}
	restricting := []windows.SIDAndAttributes{{Sid: logon}, {Sid: everyone}}
	for _, sid := range capabilities {
		restricting = append(restricting, windows.SIDAndAttributes{Sid: sid})
	}
	var token windows.Token
	const disableMaxPrivilege, writeRestricted = 0x1, 0x8
	ok, _, err := createDSHRestrictedToken.Call(uintptr(original), disableMaxPrivilege|writeRestricted,
		0, 0, 0, 0, uintptr(len(restricting)), uintptr(unsafe.Pointer(&restricting[0])), uintptr(unsafe.Pointer(&token)))
	runtime.KeepAlive(restricting)
	if ok == 0 {
		return 0, err
	}
	low, err := windows.CreateWellKnownSid(windows.WinLowLabelSid)
	if err == nil {
		label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
		err = windows.SetTokenInformation(token, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size())
	}
	if err == nil {
		// Allow confined children to create their own IPC objects. For writable
		// commands the private temp SID keeps those objects local to this call.
		trustee := everyone
		if len(capabilities) > 0 {
			trustee = capabilities[len(capabilities)-1]
		}
		err = grantDSHTokenDefaultACL(token, trustee)
	}
	if err != nil {
		return 0, errors.Join(err, token.Close())
	}
	return token, nil
}

func grantDSHTokenDefaultACL(token windows.Token, sid *windows.SID) error {
	var size uint32
	err := windows.GetTokenInformation(token, windows.TokenDefaultDacl, nil, 0, &size)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return err
	}
	info := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenDefaultDacl, &info[0], size, &size); err != nil {
		return err
	}
	current := *(**windows.ACL)(unsafe.Pointer(&info[0]))
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.GRANT_ACCESS, Trustee: dshTrustee(sid),
	}}, current)
	runtime.KeepAlive(info)
	if err != nil {
		return err
	}
	return windows.SetTokenInformation(token, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&acl)), uint32(unsafe.Sizeof(acl)))
}

func dshTrustee(sid *windows.SID) windows.TRUSTEE {
	return windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)}
}

func dshWindowsPath(path string) string {
	if !strings.HasPrefix(path, `\\?\`) {
		if strings.HasPrefix(path, `\\`) {
			return `\\?\UNC\` + path[2:]
		}
		return `\\?\` + path
	}
	return path
}

func openDSHDirectory(dir string) (windows.Handle, windows.ByHandleFileInformation, error) {
	var attributes windows.ByHandleFileInformation
	name, err := windows.UTF16PtrFromString(dshWindowsPath(dir))
	if err != nil {
		return 0, attributes, err
	}
	handle, err := windows.CreateFile(name, uint32(windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER), windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, attributes, err
	}
	if err := windows.GetFileInformationByHandle(handle, &attributes); err != nil {
		return 0, attributes, errors.Join(err, windows.CloseHandle(handle))
	}
	if attributes.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attributes.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return 0, attributes, errors.Join(errors.New("DSH ACL grants require a physical directory"), windows.CloseHandle(handle))
	}
	return handle, attributes, nil
}

// NTFS hard links share one security descriptor across all their names. Do
// not propagate writable ACLs to any file also reachable outside this root.
func checkDSHHardLinks(ctx context.Context, root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		name, err := windows.UTF16PtrFromString(dshWindowsPath(path))
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		var attributes windows.ByHandleFileInformation
		err = errors.Join(windows.GetFileInformationByHandle(handle, &attributes), windows.CloseHandle(handle))
		if err != nil {
			return err
		}
		if attributes.NumberOfLinks > 1 && attributes.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
			return checkDSHLinkNames(root, path, name)
		}
		return nil
	})
}

var (
	dshFindFirstLink = windows.NewLazySystemDLL("kernel32.dll").NewProc("FindFirstFileNameW")
	dshFindNextLink  = windows.NewLazySystemDLL("kernel32.dll").NewProc("FindNextFileNameW")
)

func checkDSHLinkNames(root, path string, name *uint16) error {
	// An NTFS name returned by FindFirstFileNameW is relative to its volume.
	// The buffer covers the Win32 limit for extended NTFS paths.
	buffer := make([]uint16, 32768)
	length := uint32(len(buffer))
	raw, _, err := dshFindFirstLink.Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&length)), uintptr(unsafe.Pointer(&buffer[0])))
	handle := windows.Handle(raw)
	if handle == windows.InvalidHandle {
		return fmt.Errorf("inspect DSH workspace hard links for %q: %w", path, err)
	}
	defer windows.FindClose(handle)
	for {
		absolute := filepath.VolumeName(root) + windows.UTF16ToString(buffer)
		rel, err := filepath.Rel(root, absolute)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("DSH cannot grant write access to %q because it has a hard link outside this project", path)
		}
		length = uint32(len(buffer))
		ok, _, err := dshFindNextLink.Call(uintptr(handle), uintptr(unsafe.Pointer(&length)), uintptr(unsafe.Pointer(&buffer[0])))
		if ok == 0 {
			if errors.Is(err, windows.ERROR_HANDLE_EOF) {
				return nil
			}
			return fmt.Errorf("inspect DSH workspace hard links for %q: %w", path, err)
		}
	}
}

func grantDSHDirectory(dir string, capability *windows.SID, journal string) (func() error, error) {
	handle, attributes, err := openDSHDirectory(dir)
	if err != nil {
		return nil, err
	}
	failed := func(err error) (func() error, error) {
		return nil, errors.Join(err, windows.CloseHandle(handle))
	}
	original, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, dshDirectorySecurity)
	if err != nil {
		return failed(err)
	}
	dacl, _, err := original.DACL()
	if err != nil || dacl == nil {
		return failed(errors.Join(errors.New("DSH ACL grants require an existing Windows DACL"), err))
	}
	originalLabel, _, err := original.SACL()
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		return failed(err)
	}
	labelDescriptor, err := windows.SecurityDescriptorFromString("S:(ML;OICI;NW;;;LW)")
	if err != nil {
		return failed(err)
	}
	label, _, err := labelDescriptor.SACL()
	if err != nil {
		return failed(err)
	}
	const deleteChildren = 0x40
	permissions := (windows.ACCESS_MASK(windows.FILE_GENERIC_WRITE|deleteChildren) | windows.DELETE) &^ windows.STANDARD_RIGHTS_WRITE
	grant := windows.EXPLICIT_ACCESS{AccessPermissions: permissions,
		AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT, Trustee: dshTrustee(capability)}
	updated, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{grant}, dacl)
	if err != nil {
		return failed(err)
	}
	if journal != "" {
		_, sddl, hasLabel := strings.Cut(original.String(), "S:")
		if hasLabel {
			sddl = "S:" + sddl
		}
		record := dshWindowsGrant{Path: dir, SID: capability.String(), Label: sddl,
			Volume: attributes.VolumeSerialNumber, File: uint64(attributes.FileIndexHigh)<<32 | uint64(attributes.FileIndexLow)}
		if err := privatejson.Write(journal, record); err != nil {
			return failed(err)
		}
	}
	revoke := func() error {
		err := restoreDSHDirectory(handle, capability, originalLabel)
		if err == nil && journal != "" {
			err = os.Remove(journal)
		}
		if err = errors.Join(err, windows.CloseHandle(handle)); err != nil {
			return fmt.Errorf("restore DSH directory permissions for %q: %w", dir, err)
		}
		return nil
	}
	if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, dshDirectorySecurity, nil, nil, updated, label); err != nil {
		return nil, errors.Join(err, revoke())
	}
	return revoke, nil
}

func restoreDSHDirectory(handle windows.Handle, capability *windows.SID, label *windows.ACL) error {
	current, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	acl, _, err := current.DACL()
	if err != nil {
		return err
	}
	if acl == nil {
		return errors.New("DSH directory DACL disappeared during cleanup")
	}
	revoke := windows.EXPLICIT_ACCESS{AccessMode: windows.REVOKE_ACCESS, Trustee: dshTrustee(capability)}
	restored, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{revoke}, acl)
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, dshDirectorySecurity, nil, nil, restored, label)
}

// The per-user ACL lock covers recovery, grant, process completion and revocation.
func recoverDSHWindowsGrant(journal string) error {
	data, err := os.ReadFile(journal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var record dshWindowsGrant
	if json.Unmarshal(data, &record) != nil || !filepath.IsAbs(record.Path) || !strings.HasPrefix(record.SID, "S-1-5-21-") {
		return errors.New("invalid DSH ACL recovery record")
	}
	handle, attributes, err := openDSHDirectory(record.Path)
	if errors.Is(err, os.ErrNotExist) {
		return os.Remove(journal)
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	if record.Volume != attributes.VolumeSerialNumber || record.File != uint64(attributes.FileIndexHigh)<<32|uint64(attributes.FileIndexLow) {
		return errors.New("the directory for the interrupted DSH grant has changed")
	}
	sid, err := windows.StringToSid(record.SID)
	if err != nil {
		return err
	}
	var label *windows.ACL
	if record.Label != "" {
		descriptor, err := windows.SecurityDescriptorFromString(record.Label)
		if err != nil {
			return err
		}
		label, _, err = descriptor.SACL()
		if err != nil {
			return err
		}
	}
	if err := restoreDSHDirectory(handle, sid, label); err != nil {
		return err
	}
	return os.Remove(journal)
}

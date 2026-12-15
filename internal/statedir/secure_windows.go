//go:build windows

package statedir

// Windows' own calls, through the standard library's syscall package. Each
// object is looked at through a handle opened without following a link
// (FILE_FLAG_OPEN_REPARSE_POINT), and its owner and rights are read and set
// through that handle: a name that is swapped for a link in between cannot
// make this code change the rights of another file.
//
// Signatures relied on (Microsoft's documentation):
//
//	BOOL  ConvertStringSecurityDescriptorToSecurityDescriptorW(LPCWSTR StringSecurityDescriptor,
//	        DWORD StringSDRevision, PSECURITY_DESCRIPTOR *SecurityDescriptor, PULONG SecurityDescriptorSize)
//	        the descriptor is freed with LocalFree
//	BOOL  ConvertSecurityDescriptorToStringSecurityDescriptorW(PSECURITY_DESCRIPTOR SecurityDescriptor,
//	        DWORD RequestedStringSDRevision, SECURITY_INFORMATION SecurityInformation,
//	        LPWSTR *StringSecurityDescriptor, PULONG StringSecurityDescriptorLen)
//	        the text is freed with LocalFree
//	DWORD GetSecurityInfo(HANDLE handle, SE_OBJECT_TYPE ObjectType, SECURITY_INFORMATION SecurityInfo,
//	        PSID *ppsidOwner, PSID *ppsidGroup, PACL *ppDacl, PACL *ppSacl, PSECURITY_DESCRIPTOR *ppSecurityDescriptor)
//	        returns the error code itself (0: success); the descriptor is freed with LocalFree
//	DWORD SetSecurityInfo(HANDLE handle, SE_OBJECT_TYPE ObjectType, SECURITY_INFORMATION SecurityInfo,
//	        PSID psidOwner, PSID psidGroup, PACL pDacl, PACL pSacl)
//	        returns the error code itself (0: success)
//	BOOL  GetSecurityDescriptorOwner(PSECURITY_DESCRIPTOR pSecurityDescriptor, PSID *pOwner, LPBOOL lpbOwnerDefaulted)
//	BOOL  GetSecurityDescriptorDacl(PSECURITY_DESCRIPTOR pSecurityDescriptor, LPBOOL lpbDaclPresent,
//	        PACL *pDacl, LPBOOL lpbDaclDefaulted)
//	BOOL  CreateDirectoryW(LPCWSTR lpPathName, LPSECURITY_ATTRIBUTES lpSecurityAttributes)
//	BOOL  ImpersonateSelf(SECURITY_IMPERSONATION_LEVEL ImpersonationLevel)
//	BOOL  RevertToSelf(void)
//	BOOL  OpenThreadToken(HANDLE ThreadHandle, DWORD DesiredAccess, BOOL OpenAsSelf, PHANDLE TokenHandle)
//	BOOL  LookupPrivilegeValueW(LPCWSTR lpSystemName, LPCWSTR lpName, PLUID lpLuid)
//	BOOL  AdjustTokenPrivileges(HANDLE TokenHandle, BOOL DisableAllPrivileges, PTOKEN_PRIVILEGES NewState,
//	        DWORD BufferLength, PTOKEN_PRIVILEGES PreviousState, PDWORD ReturnLength)
//	HANDLE GetCurrentThread(void)
//
// The BOOL calls report their error through GetLastError, which
// syscall's Call returns as its third value.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procStringToSD            = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procSDToString            = advapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
	procGetSecurityInfo       = advapi32.NewProc("GetSecurityInfo")
	procSetSecurityInfo       = advapi32.NewProc("SetSecurityInfo")
	procGetSDOwner            = advapi32.NewProc("GetSecurityDescriptorOwner")
	procGetSDDacl             = advapi32.NewProc("GetSecurityDescriptorDacl")
	procImpersonateSelf       = advapi32.NewProc("ImpersonateSelf")
	procRevertToSelf          = advapi32.NewProc("RevertToSelf")
	procOpenThreadToken       = advapi32.NewProc("OpenThreadToken")
	procLookupPrivilegeValueW = advapi32.NewProc("LookupPrivilegeValueW")
	procAdjustTokenPrivileges = advapi32.NewProc("AdjustTokenPrivileges")
	procCreateDirectoryW      = kernel32.NewProc("CreateDirectoryW")
	procGetCurrentThread      = kernel32.NewProc("GetCurrentThread")
)

const (
	sddlRevision1 = 1
	seFileObject  = 1 // SE_OBJECT_TYPE

	ownerSecurityInformation         = 0x00000001
	daclSecurityInformation          = 0x00000004
	protectedDaclSecurityInformation = 0x80000000

	accessReadControl = 0x00020000
	accessWriteDAC    = 0x00040000
	accessWriteOwner  = 0x00080000

	flagBackupSemantics  = 0x02000000
	flagOpenReparsePoint = 0x00200000
	attrDirectory        = 0x00000010
	attrReparsePoint     = 0x00000400

	securityImpersonation = 2 // SECURITY_IMPERSONATION_LEVEL
	tokenAdjustPrivileges = 0x0020
	tokenQuery            = 0x0008
	sePrivilegeEnabled    = 0x00000002

	errInvalidOwner = syscall.Errno(1307) // ERROR_INVALID_OWNER
)

// sddlDescriptor makes a self-relative security descriptor from SDDL text;
// the caller frees it with syscall.LocalFree.
func sddlDescriptor(s string) (uintptr, error) {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return 0, err
	}
	var sd uintptr
	r, _, e := procStringToSD.Call(uintptr(unsafe.Pointer(p)), sddlRevision1, uintptr(unsafe.Pointer(&sd)), 0)
	if r == 0 {
		return 0, e
	}
	return sd, nil
}

// sdText is the owner and access list of descriptor sd as SDDL text.
func sdText(sd uintptr) (string, error) {
	var str *uint16
	var n uint32
	r, _, e := procSDToString.Call(sd, sddlRevision1, ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&str)), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return "", e
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(str))))
	if str == nil || n == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(unsafe.Slice(str, n)), nil
}

// readRights reads the owner and access list of the object behind h.
func readRights(h syscall.Handle) (sdInfo, error) {
	var sd uintptr
	r, _, _ := procGetSecurityInfo.Call(uintptr(h), seFileObject, ownerSecurityInformation|daclSecurityInformation,
		0, 0, 0, 0, uintptr(unsafe.Pointer(&sd)))
	if r != 0 {
		return sdInfo{}, syscall.Errno(r)
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	t, err := sdText(sd)
	if err != nil {
		return sdInfo{}, err
	}
	return parseSDDL(t), nil
}

// setRights gives the object behind h the owner and the protected access
// list of sddl, replacing the whole list.
func setRights(h syscall.Handle, sddl string) error {
	sd, err := sddlDescriptor(sddl)
	if err != nil {
		return err
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	var owner, dacl uintptr
	var present, defaulted int32
	if r, _, e := procGetSDOwner.Call(sd, uintptr(unsafe.Pointer(&owner)), uintptr(unsafe.Pointer(&defaulted))); r == 0 {
		return e
	}
	if r, _, e := procGetSDDacl.Call(sd, uintptr(unsafe.Pointer(&present)), uintptr(unsafe.Pointer(&dacl)), uintptr(unsafe.Pointer(&defaulted))); r == 0 {
		return e
	}
	if owner == 0 || present == 0 || dacl == 0 {
		return errors.New("the owner and rights to set could not be made")
	}
	r, _, _ := procSetSecurityInfo.Call(uintptr(h), seFileObject,
		ownerSecurityInformation|daclSecurityInformation|protectedDaclSecurityInformation, owner, 0, dacl, 0)
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

// openEntry opens p itself (a link is opened as the link, not followed),
// with access to read and, when change is set, to set its owner and rights.
func openEntry(p string, change bool) (syscall.Handle, *syscall.ByHandleFileInformation, error) {
	n, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return syscall.InvalidHandle, nil, err
	}
	access := uint32(accessReadControl)
	if change {
		access |= accessWriteDAC | accessWriteOwner
	}
	h, err := syscall.CreateFile(n, access, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, flagBackupSemantics|flagOpenReparsePoint, 0)
	if err != nil {
		return syscall.InvalidHandle, nil, err
	}
	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		syscall.CloseHandle(h)
		return syscall.InvalidHandle, nil, err
	}
	return h, &fi, nil
}

// makeLocked creates dir with the folder's owner and rights from its
// birth; false when it was there already.
func makeLocked(dir string) (bool, error) {
	try := func(sddl string) error {
		sd, err := sddlDescriptor(sddl)
		if err != nil {
			return err
		}
		defer syscall.LocalFree(syscall.Handle(sd))
		p, err := syscall.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		sa := syscall.SecurityAttributes{SecurityDescriptor: sd}
		sa.Length = uint32(unsafe.Sizeof(sa))
		if r, _, e := procCreateDirectoryW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&sa))); r == 0 {
			return e
		}
		return nil
	}
	err := try(folderSDDL)
	if err == errInvalidOwner {
		// This account may not name Administrators as the owner: the
		// rights are set at the birth, the owner right after (lockFolder).
		err = try(folderDACLOnly)
	}
	switch err {
	case nil:
		return true, nil
	case syscall.ERROR_ALREADY_EXISTS:
		return false, nil
	case syscall.ERROR_PATH_NOT_FOUND:
		if merr := os.MkdirAll(filepath.Dir(dir), 0o755); merr != nil {
			return false, merr
		}
		return makeLocked(dir)
	}
	return false, err
}

// withPrivileges runs f with the rights to take the owner of a file and to
// set any owner and rights (SeTakeOwnershipPrivilege, SeRestorePrivilege,
// SeBackupPrivilege) switched on. SYSTEM and an elevated administrator
// have them, switched off; they are switched on in a copy of this
// process's identity for this one thread only, and the thread goes back to
// the process's own identity afterwards. Without them (not elevated) f runs
// anyway: the folder's own rights may let it do what it must.
func withPrivileges(f func() error) error {
	runtime.LockOSThread()
	r, _, _ := procImpersonateSelf.Call(securityImpersonation)
	if r == 0 {
		defer runtime.UnlockOSThread()
		return f()
	}
	th, _, _ := procGetCurrentThread.Call()
	var tok syscall.Token
	if r, _, _ := procOpenThreadToken.Call(th, tokenAdjustPrivileges|tokenQuery, 1, uintptr(unsafe.Pointer(&tok))); r != 0 {
		for _, name := range []string{"SeTakeOwnershipPrivilege", "SeRestorePrivilege", "SeBackupPrivilege"} {
			enablePrivilege(tok, name)
		}
		tok.Close()
	}
	err := f()
	if r, _, _ := procRevertToSelf.Call(); r == 0 {
		// The thread could not go back: it stays with this goroutine and
		// is not handed to other work.
		return err
	}
	runtime.UnlockOSThread()
	return err
}

type luid struct {
	low  uint32
	high int32
}

// tokenPrivileges is TOKEN_PRIVILEGES with one entry (16 bytes).
type tokenPrivileges struct {
	count      uint32
	luid       luid
	attributes uint32
}

func enablePrivilege(tok syscall.Token, name string) {
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return
	}
	var tp tokenPrivileges
	if r, _, _ := procLookupPrivilegeValueW.Call(0, uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&tp.luid))); r == 0 {
		return
	}
	tp.count, tp.attributes = 1, sePrivilegeEnabled
	procAdjustTokenPrivileges.Call(uintptr(tok), 0, uintptr(unsafe.Pointer(&tp)), 0, 0, 0)
}

func secure(dir string) (*Report, error) {
	r := &Report{}
	err := withPrivileges(func() error { return secureIn(dir, r) })
	return r, err
}

func secureIn(dir string, r *Report) error {
	for try := 0; ; try++ {
		made, err := makeLocked(dir)
		if err != nil {
			return fmt.Errorf("making it: %v", err)
		}
		r.Created = r.Created || made
		h, fi, err := openEntry(dir, true)
		if err != nil {
			return fmt.Errorf("opening it: %v", err)
		}
		if fi.FileAttributes&attrReparsePoint != 0 {
			syscall.CloseHandle(h)
			// A link in the folder's place leads elsewhere: hcimig never
			// makes one. The link goes (not what it leads to), and the
			// folder is made.
			if try > 0 {
				return errors.New("it is a link to another place, not a folder")
			}
			if err := os.Remove(dir); err != nil {
				return fmt.Errorf("it is a link to another place, not a folder, and the link could not be removed: %v", err)
			}
			r.Untrusted = append(r.Untrusted, dir)
			continue
		}
		if fi.FileAttributes&attrDirectory == 0 {
			syscall.CloseHandle(h)
			return errors.New("it is a file, not a folder")
		}
		err = lockFolder(h, r)
		syscall.CloseHandle(h)
		if err != nil {
			return err
		}
		break
	}
	var stuck []string
	checkEntries(dir, r, &stuck)
	if len(stuck) > 0 {
		return fmt.Errorf("these were not made by hcimig and could not be removed (open in another program?): %s", strings.Join(stuck, ", "))
	}
	return nil
}

// lockFolder gives the folder behind h its owner and rights when they are
// not right, and reads them back.
func lockFolder(h syscall.Handle, r *Report) error {
	before, err := readRights(h)
	if err != nil {
		return fmt.Errorf("reading its owner and rights: %v", err)
	}
	if before.folderLocked() {
		return nil
	}
	if err := setRights(h, folderSDDL); err != nil {
		return fmt.Errorf("setting its owner and rights: %v", err)
	}
	after, err := readRights(h)
	if err != nil {
		return fmt.Errorf("reading its owner and rights back: %v", err)
	}
	if !after.folderLocked() {
		return errors.New("its owner and rights were set, but reading them back shows " + after.summary())
	}
	r.Repaired = true
	return nil
}

// checkEntries looks at every entry of dir (see the package comment).
func checkEntries(dir string, r *Report, stuck *[]string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		*stuck = append(*stuck, dir+" (its entries could not be listed: "+err.Error()+")")
		return
	}
	for _, e := range ents {
		checkEntry(filepath.Join(dir, e.Name()), r, stuck)
	}
}

func checkEntry(p string, r *Report, stuck *[]string) {
	untrusted := func() {
		r.Untrusted = append(r.Untrusted, p)
		if _, err := os.Lstat(p); err == nil {
			*stuck = append(*stuck, p)
		}
	}
	h, fi, err := openEntry(p, true)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		// A file being deleted (the lock of a service that is ending)
		// cannot be opened for a moment and is then gone.
		time.Sleep(200 * time.Millisecond)
		if _, lerr := os.Lstat(p); os.IsNotExist(lerr) {
			return
		}
		// Its rights cannot even be read: removed through the folder's
		// own right to delete what is in it.
		os.Remove(p)
		untrusted()
		return
	}
	isDir := fi.FileAttributes&attrDirectory != 0
	if fi.FileAttributes&attrReparsePoint != 0 {
		syscall.CloseHandle(h)
		os.Remove(p) // the link only
		untrusted()
		return
	}
	info, err := readRights(h)
	if err == nil && !info.ownerTrusted() && keptByRights(filepath.Base(p), info, isDir, fi.NumberOfLinks) {
		// A node file of an earlier build (see identityFiles): it gets the
		// owner Administrators and is kept.
		if err := setRights(h, fileSDDL); err != nil {
			*stuck = append(*stuck, p+" (its owner could not be set: "+err.Error()+")")
		} else {
			r.Resecured = append(r.Resecured, p)
		}
		syscall.CloseHandle(h)
		return
	}
	if err != nil || !info.ownerTrusted() || (!isDir && fi.NumberOfLinks > 1) {
		// A file with a second name elsewhere shares that file's rights:
		// they are not changed here, the name in this folder goes.
		if isDir {
			setRights(h, folderSDDL) // to empty it
			syscall.CloseHandle(h)
			removeTree(p)
		} else {
			syscall.CloseHandle(h)
			os.Remove(p)
		}
		untrusted()
		return
	}
	if !info.onlyTrusted() {
		sddl := fileSDDL
		if isDir {
			sddl = folderSDDL
		}
		if err := setRights(h, sddl); err != nil {
			*stuck = append(*stuck, p+" (its rights could not be set: "+err.Error()+")")
		} else {
			r.Resecured = append(r.Resecured, p)
		}
	}
	syscall.CloseHandle(h)
	if isDir {
		checkEntries(p, r, stuck)
	}
}

// removeTree removes a folder that was not made by hcimig, following no
// link in it.
func removeTree(dir string) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		h, fi, err := openEntry(p, true)
		if err != nil {
			os.Remove(p)
			continue
		}
		if fi.FileAttributes&attrDirectory != 0 && fi.FileAttributes&attrReparsePoint == 0 {
			setRights(h, folderSDDL)
			syscall.CloseHandle(h)
			removeTree(p)
			continue
		}
		syscall.CloseHandle(h)
		os.Remove(p)
	}
	os.Remove(dir)
}

// own: see Own. The file is opened as itself (a link is not followed).
func own(p string) error {
	return withPrivileges(func() error {
		h, fi, err := openEntry(p, true)
		if err != nil {
			return err
		}
		defer syscall.CloseHandle(h)
		if fi.FileAttributes&attrReparsePoint != 0 {
			return errors.New("it is a link, not a file hcimig made")
		}
		if info, err := readRights(h); err == nil && info.ownerTrusted() {
			return nil
		}
		sd, err := sddlDescriptor("O:BA")
		if err != nil {
			return err
		}
		defer syscall.LocalFree(syscall.Handle(sd))
		var owner uintptr
		var defaulted int32
		if r, _, e := procGetSDOwner.Call(sd, uintptr(unsafe.Pointer(&owner)), uintptr(unsafe.Pointer(&defaulted))); r == 0 {
			return e
		}
		if r, _, _ := procSetSecurityInfo.Call(uintptr(h), seFileObject, ownerSecurityInformation, owner, 0, 0, 0); r != 0 {
			return fmt.Errorf("giving %s the owner Administrators: %v", p, syscall.Errno(r))
		}
		return nil
	})
}

// describe reads the folder's owner and rights back for the self-check.
func describe(dir string) string {
	h, fi, err := openEntry(dir, false)
	if err != nil {
		return "its owner and rights could not be read back: " + err.Error()
	}
	defer syscall.CloseHandle(h)
	info, err := readRights(h)
	if err != nil {
		return "its owner and rights could not be read back: " + err.Error()
	}
	s := info.summary()
	if fi.FileAttributes&attrReparsePoint != 0 {
		s += ", a link (not a folder)"
	}
	return s
}

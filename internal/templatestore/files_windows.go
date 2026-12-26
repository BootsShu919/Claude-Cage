package templatestore

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/projectenv"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
	"golang.org/x/sys/windows"
)

// The desktop supplies the pool root, never a path from a project or the UI.
// This subtree is already excluded from grants and storage moves by P1.
func location(root string, create bool) (string, string, error) {
	volume := filepath.VolumeName(root)
	if len(volume) != 2 || !filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Dir(root) == root {
		return "", "", sp.ErrProjectBoundary
	}
	drive, err := windows.UTF16PtrFromString(volume + `\`)
	var flags uint32
	if err != nil || windows.GetDriveType(drive) != windows.DRIVE_FIXED ||
		windows.GetVolumeInformation(drive, nil, 0, nil, nil, &flags, nil, 0) != nil || flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return "", "", sp.ErrProjectBoundary
	}
	for p := root; filepath.Dir(p) != p; p = filepath.Dir(p) {
		ptr, e := windows.UTF16PtrFromString(p)
		if e != nil {
			return "", "", e
		}
		a, e := windows.GetFileAttributes(ptr)
		if e != nil || a&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return "", "", sp.ErrProjectBoundary
		}
	}
	if err = host.PrivateDirectory(root, false); err != nil {
		return "", "", err
	}
	if _, err = (projectenv.Pool{Root: root}).List(); err != nil {
		return "", "", err
	}
	dir := filepath.Join(root, "templates-v1")
	private, err := sp.Private(root)
	if err != nil {
		return "", "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	for _, p := range append(private, sp.Transfers(root), filepath.Dir(exe)) {
		real, e := sp.Physical(p)
		if e != nil || sp.Overlap(dir, real) || sp.Overlap(dir, p) {
			return "", "", sp.ErrProjectBoundary
		}
	}
	if err = host.PrivateDirectory(dir, create); err != nil {
		return "", "", err
	}
	owner, err := sp.DirectoryID(root)
	if err != nil {
		return "", "", err
	}
	id, err := sp.DirectoryID(dir)
	return dir, owner + "/" + id, err
}

// Open without following a reparse point. Deny writes and deletion for the
// entire audit or consumption, including the time between hashing and reading.
func pin(path string, lock bool) (*os.File, string, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, "", err
	}
	share, mode := uint32(windows.FILE_SHARE_READ), uint32(windows.OPEN_EXISTING)
	if lock {
		share, mode = 0, windows.OPEN_ALWAYS
	}
	h, err := windows.CreateFile(ptr, windows.GENERIC_READ, share, nil, mode, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if lock && errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return nil, "", ErrBusy
		}
		return nil, "", err
	}
	f := os.NewFile(uintptr(h), path)
	var i windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &i) != nil || i.NumberOfLinks != 1 || i.FileIndexHigh == 0 && i.FileIndexLow == 0 ||
		i.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 || host.CheckPrivateFile(path) != nil {
		f.Close()
		return nil, "", ErrInvalid
	}
	return f, fmt.Sprintf("%x-%08x%08x", i.VolumeSerialNumber, i.FileIndexHigh, i.FileIndexLow), nil
}

// DPAPI is scoped to the Windows user, never the machine. Domain separation
// binds a record to this pool, store and expected build even before decoding.
func protect(data []byte, scope string, seal bool) ([]byte, error) {
	if len(data) == 0 || len(data) > 64<<10 || scope == "" {
		return nil, ErrInvalid
	}
	// DPAPI can accept extra trailing bytes. Frame the complete ciphertext
	// for corruption detection. Authority still comes from DPAPI and scope.
	if !seal {
		if len(data) <= sha256.Size || [sha256.Size]byte(data) != sha256.Sum256(data[sha256.Size:]) {
			return nil, ErrInvalid
		}
		data = data[sha256.Size:]
	}
	entropy := []byte("Cage template v1/" + scope)
	key := windows.DataBlob{Size: uint32(len(entropy)), Data: &entropy[0]}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if seal {
		err = windows.CryptProtectData(&in, nil, &key, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, &key, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, ErrInvalid
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	payload := unsafe.Slice(out.Data, out.Size)
	if seal {
		sum := sha256.Sum256(payload)
		return append(sum[:], payload...), nil
	}
	return append([]byte(nil), payload...), nil
}

// No MOVEFILE_REPLACE_EXISTING. An invalid version is never silently rebuilt.
func publishDirectory(stage, final string) error {
	from, err := windows.UTF16PtrFromString(stage)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(final)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}

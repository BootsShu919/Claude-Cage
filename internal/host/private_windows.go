package host

import (
	"errors"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PrivateDirectory never adopts an existing directory or repairs its ACL.
// If requested, create only the last component, private from the first instant.
func PrivateDirectory(path string, create bool) error {
	if create {
		if err := mkdirPrivate(path); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return ownedPrivateDir(path)
}

func privateSID() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return u.User.Sid, nil
}

func protectPrivate(path string, dir bool) error {
	sid, err := privateSID()
	if err != nil {
		return err
	}
	flags := ""
	if dir {
		flags = "OICI"
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + flags + ";FA;;;" + sid.String() + ")(A;" + flags + ";FA;;;SY)")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	// An owner may replace its DACL even when the parent granted only Modify.
	// Requesting WRITE_OWNER on that path would deny a normal user's install.
	current, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := current.Owner()
	if err != nil {
		return err
	}
	information := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	var newOwner *windows.SID
	if owner == nil || !windows.EqualSid(owner, sid) {
		// An elevated process can create objects owned by Administrators.
		// Transfer them to the user so both normal and elevated launches work.
		information |= windows.OWNER_SECURITY_INFORMATION
		newOwner = sid
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, information, newOwner, nil, acl, nil)
}

func checkPrivate(path string, _ os.FileInfo) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return checkPrivateDescriptor(sd)
}

// checkPrivateDescriptor rejects security that is not owned by the current
// user or grants access to anyone but the user and SYSTEM.
func checkPrivateDescriptor(sd *windows.SECURITY_DESCRIPTOR) error {
	sid, err := privateSID()
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !windows.EqualSid(owner, sid) {
		return errors.New("private record is not owned by the current user")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return errors.New("private record has no usable access restriction")
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		// Only simple allow ACEs from our protected DACL are accepted. Unknown
		// ACE formats must not accidentally grant access that this check misses.
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("private record has an unsupported access rule")
		}
		principal := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !windows.EqualSid(principal, sid) && !principal.IsWellKnown(windows.WinLocalSystemSid) {
			return errors.New("private record is accessible to other users")
		}
	}
	return nil
}

// CheckSingleFile checks the opened object, not a fresh lookup of its name.
func CheckSingleFile(f *os.File) error {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info)
	runtime.KeepAlive(f)
	if err != nil {
		return err
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return ErrLinkedFile
	}
	return nil
}

func makeFileWritable(path string, info os.FileInfo) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	if err := CheckSingleFile(f); err != nil {
		return err
	}
	return f.Chmod(info.Mode().Perm() | 0200)
}

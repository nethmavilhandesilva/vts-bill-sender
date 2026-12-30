package main

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// The DLLs are loaded from System32 only.
func dll(name string) *syscall.LazyDLL {
	r := os.Getenv("SystemRoot")
	if r == "" {
		r = `C:\Windows`
	}
	return syscall.NewLazyDLL(filepath.Join(r, "System32", name))
}

var (
	crypt32   = dll("crypt32.dll")
	kernel32  = dll("kernel32.dll")
	shell32   = dll("shell32.dll")
	user32    = dll("user32.dll")
	advapi32  = dll("advapi32.dll")
	pProtect  = crypt32.NewProc("CryptProtectData")
	pUnprot   = crypt32.NewProc("CryptUnprotectData")
	pFree     = kernel32.NewProc("LocalFree")
	pExec     = shell32.NewProc("ShellExecuteW")
	pBox      = user32.NewProc("MessageBoxW")
	regSet    = advapi32.NewProc("RegSetKeyValueW")
	regDelete = advapi32.NewProc("RegDeleteKeyValueW")
	regGet    = advapi32.NewProc("RegGetValueW")
)

func wide(s string) unsafe.Pointer {
	p, _ := syscall.UTF16PtrFromString(s)
	return unsafe.Pointer(p)
}

// openShared opens for reading only and lets VTS read, write, rename and delete the file meanwhile.
func openShared(p string) (*os.File, error) {
	u, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(u, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	return os.NewFile(uintptr(h), p), nil
}

type blob struct {
	size uint32
	data *byte
}

// Passwords are encrypted by Windows for this user on this PC.
func dpapi(p *syscall.LazyProc, b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, nil
	}
	in, out := blob{uint32(len(b)), &b[0]}, blob{}
	const noUI = 1
	r, _, err := p.Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, noUI, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return nil, errors.New("Windows could not encrypt or decrypt a saved password: " + err.Error())
	}
	defer pFree.Call(uintptr(unsafe.Pointer(out.data)))
	return append([]byte{}, unsafe.Slice(out.data, out.size)...), nil
}

func protect(s string) (string, error) {
	b, err := dpapi(pProtect, []byte(s))
	return base64.StdEncoding.EncodeToString(b), err
}

func unprotect(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", err
	}
	b, err = dpapi(pUnprot, b)
	return string(b), err
}

func dataDir() string {
	d := os.Getenv("LOCALAPPDATA")
	if d == "" {
		d, _ = os.UserConfigDir()
	}
	return filepath.Join(d, "VTSBillSender")
}

func openBrowser(url string) {
	const showNormal = 1
	pExec.Call(0, uintptr(wide("open")), uintptr(wide(url)), 0, 0, showNormal)
}

func message(s string) {
	const information = 0x40
	pBox.Call(0, uintptr(wide(s)), uintptr(wide("VTS Bill Sender")), information)
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func autostart() bool {
	const anyType = 0xffff
	r, _, _ := regGet.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(wide(runKey)), uintptr(wide("VTSBillSender")), anyType, 0, 0, 0)
	return r == 0
}

func setAutostart(on bool) error {
	if !on {
		r, _, _ := regDelete.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(wide(runKey)), uintptr(wide("VTSBillSender")))
		if r != 0 && syscall.Errno(r) != syscall.ERROR_FILE_NOT_FOUND {
			return syscall.Errno(r)
		}
		return nil
	}
	v, err := syscall.UTF16FromString(`"` + installedPath() + `" --background`)
	if err != nil {
		return err
	}
	r, _, _ := regSet.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(wide(runKey)), uintptr(wide("VTSBillSender")),
		syscall.REG_SZ, uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2))
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

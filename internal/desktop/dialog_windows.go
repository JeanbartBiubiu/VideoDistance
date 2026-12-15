//go:build windows

package desktop

import (
	"syscall"
	"unsafe"
)

var (
	comdlg32            = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileName = comdlg32.NewProc("GetOpenFileNameW")
	procGetSaveFileName = comdlg32.NewProc("GetSaveFileNameW")
)

const (
	ofnReadOnly        = 0x00000001
	ofnOverwritePrompt = 0x00000002
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnExplorer        = 0x00080000
)

type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        unsafe.Pointer
	dwReserved        uint32
	flagsEx           uint32
}

// buildFilter encodes paired filter strings separated by NUL and terminated by double NUL.
func buildFilter(pairs ...string) []uint16 {
	var out []uint16
	for _, s := range pairs {
		u := syscall.StringToUTF16(s)
		out = append(out, u...) // includes single NUL terminator
	}
	out = append(out, 0) // double NUL terminator
	return out
}

// OpenFileDialog shows the native Windows file picker and returns the chosen path ("" if canceled).
func OpenFileDialog(title string, filterPairs ...string) (string, error) {
	fileBuf := make([]uint16, 4096)
	titleUTF16, _ := syscall.UTF16PtrFromString(title)
	var filterPtr *uint16
	if len(filterPairs) >= 2 {
		filter := buildFilter(filterPairs...)
		filterPtr = &filter[0]
	}

	ofn := openFileNameW{
		lStructSize: uint32(unsafe.Sizeof(openFileNameW{})),
		lpstrFilter: filterPtr,
		lpstrFile:   &fileBuf[0],
		nMaxFile:    uint32(len(fileBuf)),
		lpstrTitle:  titleUTF16,
		flags:       ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir | ofnReadOnly,
	}

	r, _, _ := procGetOpenFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(fileBuf), nil
}

// SaveFileDialog shows the native Windows Save As dialog and returns the chosen path ("" if canceled).
func SaveFileDialog(title, defaultName, defExt string, filterPairs ...string) (string, error) {
	fileBuf := make([]uint16, 4096)
	if defaultName != "" {
		def := syscall.StringToUTF16(defaultName)
		copy(fileBuf, def)
	}
	titleUTF16, _ := syscall.UTF16PtrFromString(title)
	defExtUTF16, _ := syscall.UTF16PtrFromString(defExt)
	var filterPtr *uint16
	if len(filterPairs) >= 2 {
		filter := buildFilter(filterPairs...)
		filterPtr = &filter[0]
	}

	ofn := openFileNameW{
		lStructSize: uint32(unsafe.Sizeof(openFileNameW{})),
		lpstrFilter: filterPtr,
		lpstrFile:   &fileBuf[0],
		nMaxFile:    uint32(len(fileBuf)),
		lpstrTitle:  titleUTF16,
		lpstrDefExt: defExtUTF16,
		flags:       ofnExplorer | ofnOverwritePrompt | ofnPathMustExist | ofnNoChangeDir,
	}

	r, _, _ := procGetSaveFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(fileBuf), nil
}

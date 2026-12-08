//go:build windows

package webui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	clsctxInprocServer      = 0x1
	clsctxAll               = 0x17

	fosNoChangeDir     = 0x00000008
	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800

	sigdnFileSysPath = 0x80058000

	hrErrorCancelled  uint32 = 0x800704C7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)
	hrRPCChangedMode  uint32 = 0x80010106 // RPC_E_CHANGED_MODE
	bifReturnOnlyDirs uint32 = 0x00000001
	bifUseNewUI       uint32 = 0x00000050
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	// {DC1C5A9C-E88A-4dde-A5A1-60F82A20AEF7}
	clsidFileOpenDialog = winGUID{
		Data1: 0xDC1C5A9C,
		Data2: 0xE88A,
		Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	// {d57c7288-d4ad-4768-be02-9d969532d960}
	iidIFileOpenDialog = winGUID{
		Data1: 0xD57C7288,
		Data2: 0xD4AD,
		Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
	// {43826d1e-e718-42ee-bc55-a1e261c37bfe}
	iidIShellItem = winGUID{
		Data1: 0x43826D1E,
		Data2: 0xE718,
		Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
	}

	ole32DLL                      = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx            = ole32DLL.NewProc("CoInitializeEx")
	procCoUninitialize            = ole32DLL.NewProc("CoUninitialize")
	procCoCreateInstance          = ole32DLL.NewProc("CoCreateInstance")
	procCoTaskMemFree             = ole32DLL.NewProc("CoTaskMemFree")
	shell32DLL                    = syscall.NewLazyDLL("shell32.dll")
	procSHCreateItemFromParseName = shell32DLL.NewProc("SHCreateItemFromParsingName")
	procSHBrowseForFolderW        = shell32DLL.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW      = shell32DLL.NewProc("SHGetPathFromIDListW")
	user32DLL                     = syscall.NewLazyDLL("user32.dll")
	procGetForegroundWindow       = user32DLL.NewProc("GetForegroundWindow")
)

type iFileOpenDialogVtbl struct {
	QueryInterface      uintptr
	AddRef              uintptr
	Release             uintptr
	Show                uintptr
	SetFileTypes        uintptr
	SetFileTypeIndex    uintptr
	GetFileTypeIndex    uintptr
	Advise              uintptr
	Unadvise            uintptr
	SetOptions          uintptr
	GetOptions          uintptr
	SetDefaultFolder    uintptr
	SetFolder           uintptr
	GetFolder           uintptr
	GetCurrentSelection uintptr
	SetFileName         uintptr
	GetFileName         uintptr
	SetTitle            uintptr
	SetOkButtonLabel    uintptr
	SetFileNameLabel    uintptr
	GetResult           uintptr
	AddPlace            uintptr
	SetDefaultExtension uintptr
	Close               uintptr
	SetClientGuid       uintptr
	ClearClientData     uintptr
	SetFilter           uintptr
	GetResults          uintptr
	GetSelectedItems    uintptr
}

type iFileOpenDialog struct {
	vtbl *iFileOpenDialogVtbl
}

type iShellItemVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	BindToHandler  uintptr
	GetParent      uintptr
	GetDisplayName uintptr
	GetAttributes  uintptr
	Compare        uintptr
}

type iShellItem struct {
	vtbl *iShellItemVtbl
}

type browseInfoW struct {
	hwndOwner      uintptr
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
}

func hrFailed(r uintptr) bool {
	return int32(uint32(r)) < 0
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	end := unsafe.Pointer(p)
	n := 0
	for *(*uint16)(end) != 0 {
		end = unsafe.Add(end, unsafe.Sizeof(uint16(0)))
		n++
		if n >= 32768 {
			break
		}
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

// defaultPickDir opens the native Windows 10/11 Explorer folder picker dialog
// via COM IFileOpenDialog (FOS_PICKFOLDERS), falling back to SHBrowseForFolderW
// if COM instantiation is unavailable. Zero third-party dependencies, zero CGO.
func defaultPickDir(initialDir, title string) (string, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	rInit, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
	hrInit := uint32(rInit)
	if hrInit != hrRPCChangedMode {
		if hrFailed(rInit) {
			return "", false, fmt.Errorf("CoInitializeEx failed (0x%08X)", hrInit)
		}
		defer procCoUninitialize.Call()
	}

	ownerHwnd, _, _ := procGetForegroundWindow.Call()

	var dlg *iFileOpenDialog
	rCreate, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
		uintptr(unsafe.Pointer(&dlg)),
	)
	if hrFailed(rCreate) || dlg == nil {
		rCreate, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
			0,
			clsctxAll,
			uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
			uintptr(unsafe.Pointer(&dlg)),
		)
	}
	if hrFailed(rCreate) || dlg == nil {
		return pickDirLegacyBrowse(ownerHwnd, title)
	}
	defer syscall.SyscallN(dlg.vtbl.Release, uintptr(unsafe.Pointer(dlg)))

	var opts uint32
	_, _, _ = syscall.SyscallN(
		dlg.vtbl.GetOptions,
		uintptr(unsafe.Pointer(dlg)),
		uintptr(unsafe.Pointer(&opts)),
	)
	opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist | fosNoChangeDir
	if rOpt, _, _ := syscall.SyscallN(
		dlg.vtbl.SetOptions,
		uintptr(unsafe.Pointer(dlg)),
		uintptr(opts),
	); hrFailed(rOpt) {
		return "", false, fmt.Errorf("IFileOpenDialog.SetOptions failed (0x%08X)", uint32(rOpt))
	}

	if strings.TrimSpace(title) != "" {
		if titleUTF16, err := syscall.UTF16PtrFromString(title); err == nil {
			_, _, _ = syscall.SyscallN(
				dlg.vtbl.SetTitle,
				uintptr(unsafe.Pointer(dlg)),
				uintptr(unsafe.Pointer(titleUTF16)),
			)
			runtime.KeepAlive(titleUTF16)
		}
	}

	if cleaned := strings.TrimSpace(initialDir); cleaned != "" {
		absDir, err := filepath.Abs(cleaned)
		if err == nil {
			cleaned = absDir
		}
		if fi, err := os.Stat(cleaned); err == nil && fi.IsDir() {
			if dirUTF16, err := syscall.UTF16PtrFromString(cleaned); err == nil {
				var folderItem *iShellItem
				rItem, _, _ := procSHCreateItemFromParseName.Call(
					uintptr(unsafe.Pointer(dirUTF16)),
					0,
					uintptr(unsafe.Pointer(&iidIShellItem)),
					uintptr(unsafe.Pointer(&folderItem)),
				)
				runtime.KeepAlive(dirUTF16)
				if !hrFailed(rItem) && folderItem != nil {
					_, _, _ = syscall.SyscallN(
						dlg.vtbl.SetDefaultFolder,
						uintptr(unsafe.Pointer(dlg)),
						uintptr(unsafe.Pointer(folderItem)),
					)
					_, _, _ = syscall.SyscallN(
						dlg.vtbl.SetFolder,
						uintptr(unsafe.Pointer(dlg)),
						uintptr(unsafe.Pointer(folderItem)),
					)
					_, _, _ = syscall.SyscallN(
						folderItem.vtbl.Release,
						uintptr(unsafe.Pointer(folderItem)),
					)
				}
			}
		}
	}

	rShow, _, _ := syscall.SyscallN(dlg.vtbl.Show, uintptr(unsafe.Pointer(dlg)), ownerHwnd)
	if uint32(rShow) == hrErrorCancelled {
		return "", true, nil
	}
	if hrFailed(rShow) && ownerHwnd != 0 {
		// Retry unowned if the foreground HWND belonged to an elevated or closed window.
		rShow, _, _ = syscall.SyscallN(dlg.vtbl.Show, uintptr(unsafe.Pointer(dlg)), 0)
		if uint32(rShow) == hrErrorCancelled {
			return "", true, nil
		}
	}
	if hrFailed(rShow) {
		return "", false, fmt.Errorf("打开系统文件夹选择对话框失败 (0x%08X)", uint32(rShow))
	}

	var resultItem *iShellItem
	rRes, _, _ := syscall.SyscallN(
		dlg.vtbl.GetResult,
		uintptr(unsafe.Pointer(dlg)),
		uintptr(unsafe.Pointer(&resultItem)),
	)
	if hrFailed(rRes) || resultItem == nil {
		return "", false, fmt.Errorf("读取所选文件夹失败 (0x%08X)", uint32(rRes))
	}
	defer syscall.SyscallN(resultItem.vtbl.Release, uintptr(unsafe.Pointer(resultItem)))

	var pszPath *uint16
	rName, _, _ := syscall.SyscallN(
		resultItem.vtbl.GetDisplayName,
		uintptr(unsafe.Pointer(resultItem)),
		sigdnFileSysPath,
		uintptr(unsafe.Pointer(&pszPath)),
	)
	if hrFailed(rName) || pszPath == nil {
		return "", false, fmt.Errorf("解析文件夹路径失败 (0x%08X)", uint32(rName))
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pszPath)))

	selected := strings.TrimSpace(utf16PtrToString(pszPath))
	if selected == "" {
		return "", true, nil
	}
	return filepath.Clean(selected), false, nil
}

func pickDirLegacyBrowse(ownerHwnd uintptr, title string) (string, bool, error) {
	displayBuf := make([]uint16, 260)
	var titlePtr *uint16
	if strings.TrimSpace(title) != "" {
		titlePtr, _ = syscall.UTF16PtrFromString(title)
	}
	bi := browseInfoW{
		hwndOwner:      ownerHwnd,
		pszDisplayName: &displayBuf[0],
		lpszTitle:      titlePtr,
		ulFlags:        bifReturnOnlyDirs | bifUseNewUI,
	}
	pidl, _, _ := procSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(displayBuf)
	if pidl == 0 {
		return "", true, nil
	}
	defer procCoTaskMemFree.Call(pidl)

	pathBuf := make([]uint16, 1024)
	ok, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&pathBuf[0])))
	if ok == 0 {
		return "", false, fmt.Errorf("无法解析所选目录路径")
	}
	selected := strings.TrimSpace(syscall.UTF16ToString(pathBuf))
	if selected == "" {
		return "", true, nil
	}
	return filepath.Clean(selected), false, nil
}

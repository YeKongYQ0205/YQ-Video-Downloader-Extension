//go:build windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileOpenDialog 按 ShObjIdl_core.h 中的 COM 虚表顺序声明前缀。
// 只为用到的方法命名，保留未用槽位，否则后面的方法会跳转到错误地址。
type fileOpenDialog struct {
	vt *struct {
		_          [2]uintptr
		release    uintptr
		show       uintptr
		_          [5]uintptr
		setOptions uintptr
		getOptions uintptr
		_          uintptr
		setFolder  uintptr
		_          [4]uintptr
		setTitle   uintptr
		_          [2]uintptr
		getResult  uintptr
	}
}

// shellItem 表示外壳目录项。初始位置和最终结果各自拥有独立的 COM 引用。
type shellItem struct {
	vt *struct {
		_              [2]uintptr
		release        uintptr
		_              [2]uintptr
		getDisplayName uintptr
	}
}

// setInitialFolder 从上次选择的位置向上寻找存在的父目录。
// 如果磁盘已断开或默认目录尚未创建，仍允许用系统默认位置打开选择框。
func (d *fileOpenDialog) setInitialFolder(path string) {
	if !filepath.IsAbs(path) {
		return
	}
	for {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(path)
		if parent == path {
			return
		}
		path = parent
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	iid, _ := windows.GUIDFromString("{43826D1E-E718-42EE-BC55-A1E261C37BFE}") // IShellItem
	createItem := windows.NewLazySystemDLL("shell32.dll").NewProc("SHCreateItemFromParsingName")
	var item *shellItem
	hr, _, _ := createItem.Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&item)))
	if int32(hr) >= 0 {
		defer syscall.SyscallN(item.vt.release, uintptr(unsafe.Pointer(item)))
		syscall.SyscallN(d.vt.setFolder, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(item)))
	}
}

const pickerTitle = "选择视频保存位置"

// pickFolder 调用 Windows 原生目录选择框。选中时返回文件系统路径，取消时返回空路径和空错误。
func pickFolder(initial string, owner uintptr) (string, error) {
	owner = pickerOwner(owner)
	if owner == 0 {
		return "", windows.ERROR_INVALID_WINDOW_HANDLE
	}
	// 把当前协程固定在一个系统线程上，确保对话框、消息循环和 COM 对象释放都在同一单线程单元内。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// x/sys 将 S_FALSE 也包装为错误，它表示线程已初始化，仍须配对调用 CoUninitialize。
	err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)
	if err != nil && err != syscall.Errno(windows.S_FALSE) {
		return "", err
	}
	defer windows.CoUninitialize()

	clsid, _ := windows.GUIDFromString("{DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}") // FileOpenDialog
	iid, _ := windows.GUIDFromString("{D57C7288-D4AD-4768-BE02-9D969532D960}")   // IFileOpenDialog
	create := windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	var dialog *fileOpenDialog
	hr, _, _ := create.Call(uintptr(unsafe.Pointer(&clsid)), 0, windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&dialog)))
	if int32(hr) < 0 {
		return "", syscall.Errno(uint32(hr))
	}
	defer syscall.SyscallN(dialog.vt.release, uintptr(unsafe.Pointer(dialog)))

	// 在原有选项上叠加限制，只选择已存在的文件夹，且不把这次选择加入最近使用列表。
	const (
		pickFolders     = 0x20
		forceFileSystem = 0x40
		pathMustExist   = 0x800
		dontAddToRecent = 0x02000000
	)
	var options uint32
	hr, _, _ = syscall.SyscallN(dialog.vt.getOptions, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&options)))
	if int32(hr) < 0 {
		return "", syscall.Errno(uint32(hr))
	}
	options |= pickFolders | forceFileSystem | pathMustExist | dontAddToRecent
	hr, _, _ = syscall.SyscallN(dialog.vt.setOptions, uintptr(unsafe.Pointer(dialog)), uintptr(options))
	if int32(hr) < 0 {
		return "", syscall.Errno(uint32(hr))
	}
	title, _ := windows.UTF16PtrFromString(pickerTitle)
	syscall.SyscallN(dialog.vt.setTitle, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(title)))
	dialog.setInitialFolder(initial)
	hr = dialog.showOwned(owner)
	if uint32(hr) == 0x800704c7 { // HRESULT_FROM_WIN32(ERROR_CANCELLED)
		return "", nil
	}
	if int32(hr) < 0 {
		return "", syscall.Errno(uint32(hr))
	}

	// 分别释放外壳对象和它返回的路径缓冲区，先复制为 Go 字符串再结束调用。
	var result *shellItem
	hr, _, _ = syscall.SyscallN(dialog.vt.getResult, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&result)))
	if int32(hr) < 0 {
		return "", syscall.Errno(uint32(hr))
	}
	defer syscall.SyscallN(result.vt.release, uintptr(unsafe.Pointer(result)))
	const sigdnFileSysPath = 0x80058000
	var path *uint16
	hr, _, _ = syscall.SyscallN(result.vt.getDisplayName, uintptr(unsafe.Pointer(result)), sigdnFileSysPath, uintptr(unsafe.Pointer(&path)))
	if int32(hr) < 0 {
		return "", syscall.Errno(uint32(hr))
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(path))
	return windows.UTF16PtrToString(path), nil
}

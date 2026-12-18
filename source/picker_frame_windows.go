//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pickerUser32    = windows.NewLazySystemDLL("user32.dll")
	pickerTimerProc = syscall.NewCallback(pickerShown)
	pickerTimers    sync.Map // 定时器 ID 对应的预期浏览器窗口句柄。
)

// pickerWindowClass 读取窗口类名，供浏览器身份判断和对话框回调校验使用。
func pickerWindowClass(hwnd windows.HWND) string {
	var buf [64]uint16
	n, _ := windows.GetClassName(hwnd, &buf[0], int32(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

// pickerBrowser 同时核对窗口类和程序文件名。部分 Electron 程序使用相同窗口类，
// 用户切走时不能让它们成为目录选择框的所有者。
func pickerBrowser(class, path string) bool {
	if !strings.HasPrefix(class, "Chrome_WidgetWin_") {
		return false
	}
	switch strings.ToLower(filepath.Base(path)) {
	case "chrome.exe", "msedge.exe", "quetta.exe":
		return true
	}
	return false
}

// pickerOwner 优先使用浏览器提供的句柄。后台服务启动本地组件时可能传零，此时验证前台进程。
// 工具栏弹窗失去焦点就可能关闭，取最上层所有者可让选择框继续依附于浏览器窗口。
func pickerOwner(owner uintptr) uintptr {
	candidate := owner
	if owner == 0 {
		candidate = uintptr(windows.GetForegroundWindow())
	}
	const gaRootOwner = 3
	root, _, _ := pickerUser32.NewProc("GetAncestor").Call(candidate, gaRootOwner)
	hwnd := windows.HWND(root)
	if root == 0 || !windows.IsWindowVisible(hwnd) {
		return 0
	}
	if owner != 0 {
		return root
	}

	// 只有从前台窗口推断所有者时才需要查询进程，无法验证时放弃弹窗。
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil || pid == 0 {
		return 0
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(process)
	var path [32768]uint16 // 进程路径可能超过传统的 MAX_PATH 限制。
	size := uint32(len(path))
	if windows.QueryFullProcessImageName(process, 0, &path[0], &size) != nil {
		return 0
	}
	if !pickerBrowser(pickerWindowClass(hwnd), windows.UTF16ToString(path[:size])) {
		return 0
	}
	return root
}

// showOwned 让系统对话框进入模态消息循环后再更新图标，避免外壳初始化时覆盖它。
// 定时器依附当前 COM 线程，无需再创建一个可见窗口。
func (d *fileOpenDialog) showOwned(owner uintptr) uintptr {
	if !windows.IsWindowVisible(windows.HWND(owner)) {
		return 0x80070578 // HRESULT_FROM_WIN32(ERROR_INVALID_WINDOW_HANDLE)
	}
	timer, _, _ := pickerUser32.NewProc("SetTimer").Call(0, 0, 80, pickerTimerProc)
	if timer != 0 {
		pickerTimers.Store(timer, owner)
		defer stopPickerTimer(timer)
	}
	hr, _, _ := syscall.SyscallN(d.vt.show, uintptr(unsafe.Pointer(d)), owner)
	return hr
}

// stopPickerTimer 可由回调和退出路径同时调用，只有取到对应记录的一方负责停止计时。
func stopPickerTimer(timer uintptr) {
	if _, ok := pickerTimers.LoadAndDelete(timer); ok {
		pickerUser32.NewProc("KillTimer").Call(0, timer)
	}
}

// pickerShown 核对窗口类、所属线程、所有者和标题，确保只修改本次弹出的目录选择框。
func pickerShown(_, _, timer, _ uintptr) uintptr {
	expected, ok := pickerTimers.Load(timer)
	if !ok {
		return 0 // 停止计时前排入消息队列的旧回调。
	}
	handle, _, _ := pickerUser32.NewProc("GetActiveWindow").Call()
	hwnd := windows.HWND(handle)
	if hwnd == 0 || !windows.IsWindowVisible(hwnd) || pickerWindowClass(hwnd) != "#32770" {
		return 0
	}
	const gwOwner = 4
	owner, _, _ := pickerUser32.NewProc("GetWindow").Call(handle, gwOwner)
	tid, _ := windows.GetWindowThreadProcessId(hwnd, nil)
	if tid != windows.GetCurrentThreadId() || owner != expected.(uintptr) {
		return 0
	}
	var caption [64]uint16
	pickerUser32.NewProc("GetWindowTextW").Call(handle, uintptr(unsafe.Pointer(&caption[0])), uintptr(len(caption)))
	if windows.UTF16ToString(caption[:]) == pickerTitle {
		stopPickerTimer(timer)
		setPickerIcon(handle)
	}
	return 0
}

// setPickerIcon 从本地组件资源中读取大小图标共用的图像，更新标题栏并避免出现独立任务栏按钮。
func setPickerIcon(hwnd uintptr) {
	const (
		iconResource      = 101
		imageIcon         = 1
		lrDefaultSize     = 0x0040
		lrShared          = 0x8000
		wmSetIcon         = 0x0080
		gwlExStyle        = ^uintptr(19) // -20
		wsExDlgModalFrame = 0x00000001
		wsExAppWindow     = 0x00040000
	)
	var exe windows.Handle
	if windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &exe) != nil {
		return
	}
	icon, _, _ := pickerUser32.NewProc("LoadImageW").Call(uintptr(exe), iconResource, imageIcon, 0, 0, lrDefaultSize|lrShared)
	if icon == 0 {
		return
	}
	send := pickerUser32.NewProc("SendMessageW")
	send.Call(hwnd, wmSetIcon, 1, icon)
	send.Call(hwnd, wmSetIcon, 0, icon)

	style, _, _ := pickerUser32.NewProc("GetWindowLongW").Call(hwnd, gwlExStyle)
	if frame := style &^ (wsExDlgModalFrame | wsExAppWindow); frame != style {
		pickerUser32.NewProc("SetWindowLongW").Call(hwnd, gwlExStyle, frame)
		// 通知系统重绘非客户区，保留窗口位置、大小、激活状态和层叠顺序。
		const refresh = 0x20 | 0x10 | 0x04 | 0x02 | 0x01
		pickerUser32.NewProc("SetWindowPos").Call(hwnd, 0, 0, 0, 0, 0, refresh)
	}
}

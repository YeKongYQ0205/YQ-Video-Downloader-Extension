//go:build windows

package main

import (
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IShellWindows 的虚表前缀，顺序见 exdisp.h。FindWindowSW 按完整目录标识查找，
// 不能靠标题或枚举顺序判断，否则可能把其他同名目录带到前台。
type shellWindows struct {
	vt *struct {
		_          [2]uintptr
		release    uintptr
		_          [12]uintptr
		findWindow uintptr
	}
}

type shellVariant [3]uint64 // Win64 VARIANT

func (s *shellWindows) folderWindow(location *shellVariant) uintptr {
	const (
		swcExplorer = 0
		swcBrowser  = 1
		gaRoot      = 2
	)
	var root shellVariant
	for _, class := range []uintptr{swcBrowser, swcExplorer} {
		var handle uint32
		var dispatch uintptr
		hr, _, _ := syscall.SyscallN(s.vt.findWindow, uintptr(unsafe.Pointer(s)), uintptr(unsafe.Pointer(location)),
			uintptr(unsafe.Pointer(&root)), class, uintptr(unsafe.Pointer(&handle)), 0, uintptr(unsafe.Pointer(&dispatch)))
		if hr != 0 || handle == 0 || !windows.IsWindowVisible(windows.HWND(handle)) {
			continue
		}
		// Windows 11 返回的可能是标签页。只取可见标签页所在的资源管理器主窗口。
		hwnd, _, _ := pickerUser32.NewProc("GetAncestor").Call(uintptr(handle), gaRoot)
		if pickerWindowClass(windows.HWND(hwnd)) == "CabinetWClass" {
			return hwnd
		}
	}
	return 0
}

// 只比较最近输入的时间，避免用户主动切回浏览器后再次激活目录。
func lastInputTime() uint32 {
	info := struct{ size, tick uint32 }{size: 8}
	pickerUser32.NewProc("GetLastInputInfo").Call(uintptr(unsafe.Pointer(&info)))
	return info.tick
}

// explorerAbove 单独检查显示顺序。Windows 可以把键盘焦点留在浏览器中，
// 此时资源管理器仍应在浏览器上方。遍历有上限，避免窗口销毁或换序时反复访问。
func explorerAbove(target, browser uintptr) bool {
	const gwHwndPrev = 3
	getWindow := pickerUser32.NewProc("GetWindow")
	for i := 0; i < 512 && browser != 0; i++ {
		browser, _, _ = getWindow.Call(browser, gwHwndPrev)
		if browser == target {
			return true
		}
	}
	return false
}

// raiseExplorer 在激活被拒绝、普通 HWND_TOP 也受限时，将目标移到普通窗口最前。
// 两次调整在同一线程紧接着完成，不等待定时器，也不改动用户原本就置顶的窗口。
func raiseExplorer(target uintptr) {
	const (
		gwlExStyle     = ^uintptr(19) // -20
		wsExTopmost    = 0x0008
		hwndTopmost    = ^uintptr(0)
		hwndNotTopmost = ^uintptr(1)
		flags          = 0x0200 | 0x0010 | 0x0002 | 0x0001 // NOOWNERZORDER | NOACTIVATE | NOMOVE | NOSIZE
		swpAsync       = 0x4000
	)
	style, _, _ := pickerUser32.NewProc("GetWindowLongW").Call(target, gwlExStyle)
	if style&wsExTopmost != 0 {
		return
	}
	set := pickerUser32.NewProc("SetWindowPos")
	if ok, _, _ := set.Call(target, hwndTopmost, 0, 0, 0, 0, flags); ok != 0 {
		if restored, _, _ := set.Call(target, hwndNotTopmost, 0, 0, 0, 0, flags); restored == 0 {
			set.Call(target, hwndNotTopmost, 0, 0, 0, 0, flags|swpAsync)
		}
	}
}

// foregroundFolder 在调用 ShellExecute 的同一 COM 线程上短暂等待目录窗口注册。
// 如果无法定位到该目录，仍保留系统的打开结果，不操作其他窗口。
func foregroundFolder(dir *uint16, owner uintptr) {
	deadline := time.Now().Add(2 * time.Second)
	shell := windows.NewLazySystemDLL("shell32.dll")
	var pidl unsafe.Pointer
	hr, _, _ := shell.NewProc("SHParseDisplayName").Call(uintptr(unsafe.Pointer(dir)), 0, uintptr(unsafe.Pointer(&pidl)), 0, 0)
	if int32(hr) < 0 || pidl == nil {
		return
	}
	defer windows.CoTaskMemFree(pidl)
	size, _, _ := shell.NewProc("ILGetSize").Call(uintptr(pidl))
	var location shellVariant
	init := windows.NewLazySystemDLL("propsys.dll").NewProc("InitVariantFromBuffer")
	hr, _, _ = init.Call(uintptr(pidl), size, uintptr(unsafe.Pointer(&location)))
	if int32(hr) < 0 {
		return
	}
	defer windows.NewLazySystemDLL("oleaut32.dll").NewProc("VariantClear").Call(uintptr(unsafe.Pointer(&location)))

	clsid, _ := windows.GUIDFromString("{9BA05972-F6A8-11CF-A442-00A0C90A8F39}") // ShellWindows
	iid, _ := windows.GUIDFromString("{85CB6900-4D95-11CF-960C-0080C7F4EE85}")   // IShellWindows
	var list *shellWindows
	create := windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	hr, _, _ = create.Call(uintptr(unsafe.Pointer(&clsid)), 0, windows.CLSCTX_LOCAL_SERVER,
		uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&list)))
	if int32(hr) < 0 || list == nil {
		return
	}
	defer syscall.SyscallN(list.vt.release, uintptr(unsafe.Pointer(list)))

	// 工具栏弹窗收起时浏览器可能短暂取回焦点。只在原浏览器仍位于前台时重试，
	// 用户主动切换应用、返回浏览器或打开模态框时停止。
	var activeSince time.Time
	var shown uintptr
	var input uint32
	for ; time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		target := list.folderWindow(&location)
		front := uintptr(windows.GetForegroundWindow())
		if front == 0 {
			continue
		}
		if front != target && pickerOwner(front) != owner {
			return
		}
		if shown != 0 && (target != shown || lastInputTime() != input) {
			return
		}
		if front == target {
			if activeSince.IsZero() {
				activeSince = time.Now()
				shown, input = target, lastInputTime()
			} else if time.Since(activeSince) >= 350*time.Millisecond {
				return
			}
			continue
		}
		activeSince = time.Time{}
		if target == 0 {
			continue
		}
		if enabled, _, _ := pickerUser32.NewProc("IsWindowEnabled").Call(owner); enabled == 0 {
			return
		}
		if iconic, _, _ := pickerUser32.NewProc("IsIconic").Call(target); iconic != 0 {
			pickerUser32.NewProc("ShowWindowAsync").Call(target, windows.SW_RESTORE)
			continue
		}
		pickerUser32.NewProc("SetForegroundWindow").Call(target)
		// 激活可能异步完成，也可能只闪烁任务栏。只有原浏览器仍遮住目标时才调整层级。
		if !explorerAbove(target, front) && uintptr(windows.GetForegroundWindow()) == front {
			raiseExplorer(target)
		}
		if shown == 0 && explorerAbove(target, front) {
			shown, input = target, lastInputTime()
		}
	}
}

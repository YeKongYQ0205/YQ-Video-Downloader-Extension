//go:build windows

package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// dirs 由 Windows 的本地应用数据目录和当前可执行文件位置推导路径，不依赖启动时的工作目录。
func dirs() (locations, error) {
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return locations{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return locations{}, err
	}
	return locations{
		root: `D:\YQ_Downloads`,
		work: filepath.Join(local, "YQ", stateDirectory, "active"),
		bin:  filepath.Dir(exe),
	}, nil
}

var errInUse = errors.New("YQ state in use")

// 以命名对象的存活期表示占用，进程异常退出后 Windows 也会关闭句柄。
// CreateMutex 在对象已存在时仍返回可用句柄。共享引用和独占访问分别处理这个结果。
func mutexRef(key string) (closeRef func(), exists bool, err error) {
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf(`Local\YQVideoBatch_%x`, sha256.Sum256([]byte(strings.ToLower(key)))))
	m, err := windows.CreateMutex(nil, false, name)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if m != 0 {
			windows.CloseHandle(m)
		}
		return nil, false, err
	}
	return func() { windows.CloseHandle(m) }, err != nil, nil
}

func exclusive(key string) (func(), error) {
	release, exists, err := mutexRef(key)
	if exists {
		release()
		return nil, errInUse
	}
	return release, err
}

// 安装与卸载沿用旧版锁名，任何一个浏览器仍连接时都不能清理数据。
func lock(p locations) (func(), error) { return exclusive(p.work) }

// 仅为启动登记和偏好读写这种短操作等待，不串行化检索、下载或目录选择。
func briefLock(key string) (func(), error) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		release, err := exclusive(key)
		if err != errInUse || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// openFolder 只把已存在的绝对目录交给系统打开，避免把普通文件当成目录执行。
func openFolder(path string, owner uintptr) error {
	if !filepath.IsAbs(path) {
		return errors.New("invalid folder")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return errors.New("folder not found")
	}
	dir, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)
	comReady := err == nil || err == syscall.Errno(windows.S_FALSE)
	if comReady {
		defer windows.CoUninitialize()
	}
	if err := windows.ShellExecute(windows.Handle(owner), verb, dir, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return err
	}
	if owner != 0 && comReady {
		foregroundFolder(dir, owner)
	}
	return nil
}

// downloader 固定从配套目录调用工具，并显式指定合并工具的位置。参数逐项传入，不拼接命令行脚本。
func downloader(p locations, args []string) *exec.Cmd {
	cmd := exec.Command(filepath.Join(p.bin, "yt-dlp.exe"), append([]string{"--ffmpeg-location", p.bin}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

// startProcess 为一次传输创建单独的 Windows 作业对象，将下载器及其子进程一起管理。
// 暂停或退出时关闭作业句柄，只终止本项的进程树，其他并发下载继续运行。
func startProcess(cmd *exec.Cmd) (func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	release := func() { windows.CloseHandle(job) }
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	// 在启动子进程前设置关闭作业时终止成员的策略，避免合并进程在取消后继续写文件。
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		release()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		release()
		return nil, err
	}
	child, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, child)
		windows.CloseHandle(child)
	}
	// 如果进程已启动但未能加入作业，关闭作业句柄不足以停止它，还需显式终止并等待回收。
	if err != nil {
		release()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return release, nil
}

package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// storagePath 从目标一路向上检查现有目录。即使最末级还不存在，
// 上层的目录联接或符号链接仍可能把读写引到别处。
func storagePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("invalid storage path")
	}
	for dir := path; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || storageLink(info) {
			return errors.New("redirected storage directory")
		}
	}
	return nil
}

// storageLink 识别 Windows 重解析点。拿不到可靠的原生属性时按不安全路径处理。
func storageLink(info os.FileInfo) bool {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attrs.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// stateFile 允许尚未创建的文件。已有对象必须是普通文件且不能是重解析点。
func stateFile(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || storageLink(info) {
		return errors.New("invalid state file")
	}
	return nil
}

// 不能先截断再查硬链接。用同一个句柄核对文件类型和链接数，禁止跟随末级重解析点，
// 句柄存活时允许其他读者，但不允许其他进程写入或替换文件。
func openPrivateFile(path string, access, creation uint32) (*os.File, error) {
	return openCheckedFile(path, access, windows.FILE_SHARE_READ, creation)
}

func openCheckedFile(path string, access, share, creation uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, access, share, nil, creation, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.NumberOfLinks != 1 ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		windows.CloseHandle(h)
		return nil, errors.New("shared or redirected file")
	}
	return os.NewFile(uintptr(h), path), nil
}

func checkPrivateFile(path string) error {
	f, err := openPrivateFile(path, windows.FILE_READ_ATTRIBUTES, windows.OPEN_EXISTING)
	if err != nil {
		return err
	}
	return f.Close()
}

// 查询进度时下载器可能正在追加索引。只读快照不妨碍它继续写入，读取量仍限制在打开时的长度内。
func openArchive(path string) (*os.File, int64, error) {
	f, err := openCheckedFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.OPEN_EXISTING)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil || info.Size() < 0 || info.Size() > 16<<20 {
		f.Close()
		return nil, 0, errors.New("invalid download archive size")
	}
	return f, info.Size(), nil
}

// 在同一只读句柄上检查长度再分配内存。限制包含空白与未知字段在内的整份记录。
func readStateFile(path string, limit int64) ([]byte, error) {
	f, err := openPrivateFile(path, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > limit {
		return nil, errors.New("invalid state file size")
	}
	data := make([]byte, info.Size())
	_, err = io.ReadFull(f, data)
	return data, err
}

// 分片只在校验句柄后才可清零。续写时核对真实文件尾，不能从过期的偏移开始写。
func openPiece(path string, offset int64) (*os.File, error) {
	if err := storagePath(filepath.Dir(path)); err != nil {
		return nil, err
	}
	creation := uint32(windows.OPEN_EXISTING)
	if offset == 0 {
		creation = windows.OPEN_ALWAYS
	}
	f, err := openPrivateFile(path, windows.GENERIC_WRITE, creation)
	if err != nil {
		return nil, err
	}
	if offset == 0 {
		err = f.Truncate(0)
	} else {
		var end int64
		end, err = f.Seek(0, io.SeekEnd)
		if err == nil && end != offset {
			err = errors.New("partial size changed")
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// 配置标识仅接受扩展生成的固定长度小写十六进制串，任何浏览器输入都不能指定路径。
var profilePattern = regexp.MustCompile("^[0-9a-f]{32}$")

func profileWork(name string) bool {
	id, ok := strings.CutPrefix(name, "active-")
	return ok && profilePattern.MatchString(id)
}

// checkWork 限定工作目录的固定层级，保留旧版 active 以及新版每个配置自己的目录。
func (p locations) checkWork() error {
	name := filepath.Base(p.work)
	if (name != "active" && !profileWork(name)) || filepath.Base(filepath.Dir(p.work)) != stateDirectory ||
		filepath.Base(filepath.Dir(filepath.Dir(p.work))) != "YQ" || strings.EqualFold(p.work, p.root) {
		return errors.New("unexpected state directory")
	}
	return storagePath(p.work)
}

// temp 始终位于默认下载根目录下。更改成品保存位置不会迁移续传文件。
func (p locations) temp() string { return filepath.Join(p.root, ".temp") }

// checkTemp 先排除磁盘根和不安全的默认目录，再逐级检查临时目录。
func (p locations) checkTemp() error {
	if filepath.Dir(p.root) == p.root || !p.safeRoot(p.root) {
		return errors.New("invalid default directory")
	}
	return storagePath(p.temp())
}

// prepareTemp 只有验证通过才创建目录，保证不同入口使用相同的检查。
func (p locations) prepareTemp() error {
	if err := p.checkTemp(); err != nil {
		return err
	}
	return os.MkdirAll(p.temp(), 0700)
}

// parts 按用户及浏览器配置的任务路径摘要和批次 ID 划分续传目录。
// 不同 Windows 账户即使共用 D 盘，也不会仅凭相同时间戳找到同一份分片。
func (p locations) parts(id string) string {
	profile := sha256.Sum256([]byte(strings.ToLower(p.work)))
	return filepath.Join(p.temp(), fmt.Sprintf("yq-%x-%s", profile[:8], id))
}

// 每个续传目录建立同名标记文件，内容绑定当前批次目录，清理前必须再次核对。
const resumeMarker = ".yq-resume"

// ownedParts 先验证任务编号和路径，再检查标记文件内容是否等于目录名。
// 目录恰好同名不足以证明它属于本批次。
func (p locations) ownedParts(id string) error {
	if !idPattern.MatchString(id) {
		return errors.New("invalid batch ID")
	}
	dir := p.parts(id)
	if err := storagePath(dir); err != nil {
		return err
	}
	marker := filepath.Join(dir, resumeMarker)
	value, err := readStateFile(marker, int64(len(filepath.Base(dir))))
	if err != nil || string(value) != filepath.Base(dir) {
		return errors.New("unexpected resume directory")
	}
	return nil
}

// 恢复和清理均拒绝重解析点。续写前还需拒绝共享文件，清理则只移除批次内的目录项。
func checkPartTree(dir string, resume bool) error {
	return filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if storageLink(info) || path == dir && !info.IsDir() {
			return errors.New("redirected temporary data")
		}
		if resume && !info.IsDir() {
			return checkPrivateFile(path)
		}
		return nil
	})
}

// 排队、暂停或重试期间文件可能发生变化。只核对本项，同时返回本轮已检查的归档行数。
func (p locations) checkInputFiles(t task, i int) (int, error) {
	if err := p.ownedParts(t.ID); err != nil {
		return 0, err
	}
	count, err := readArchiveCount(p.archive(t.ID, i))
	if err != nil {
		return 0, err
	}
	dir := p.parts(t.ID)
	if len(t.URLs) > 1 && t.Concurrency != 0 {
		dir = filepath.Join(dir, fmt.Sprintf("%02d", i+1))
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			return count, nil
		}
	}
	return count, checkPartTree(dir, true)
}

// prepareParts 新建目录时写入所有权标记。复用现有目录时必须验证标记及全部子项，不能擅自接管。
func (p locations) prepareParts(id string) error {
	if !idPattern.MatchString(id) {
		return errors.New("invalid batch ID")
	}
	if err := p.prepareTemp(); err != nil {
		return err
	}
	dir := p.parts(id)
	if err := os.Mkdir(dir, 0700); err == nil {
		return writeNewFile(filepath.Join(dir, resumeMarker), []byte(filepath.Base(dir)))
	} else if !os.IsExist(err) {
		return err
	}
	if err := p.ownedParts(id); err != nil {
		return err
	}
	return checkPartTree(dir, true)
}

// clearParts 先验证目录归属，再清理分片，最后才移除所有权标记。
// 若文件被占用导致中途失败，保留标记与任务记录供下次重试。
func (p locations) clearParts(id string) error {
	if err := p.checkTemp(); err != nil {
		return err
	}
	dir := p.parts(id)
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return nil
	}
	if err := p.ownedParts(id); err != nil {
		return err
	}
	if err := checkPartTree(dir, false); err != nil {
		return err
	}
	if err := emptyParts(dir); err != nil {
		return err
	}
	// emptyParts 返回后目录句柄已关闭，此时才能在 Windows 上移除空目录。
	return os.Remove(dir)
}

// emptyParts 将所有相对操作限定在已打开的批次目录内，保留标记直至其他项均清理成功。
func emptyParts(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != resumeMarker {
			if err := root.RemoveAll(entry.Name()); err != nil {
				return err
			}
		}
	}
	return root.Remove(resumeMarker)
}

// cleanup 按当前有效任务定位分片，只移除已知状态文件。任一步失败就保留后续信息。
// 成品目录和不认识的用户文件不属于这个清理流程。
func (p locations) cleanup() error {
	if err := p.checkWork(); err != nil {
		return err
	}
	t, err := p.load()
	if err == nil {
		if err := p.clearParts(t.ID); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, name := range []string{"task.json.tmp", "task.json"} {
		path := filepath.Join(p.work, name)
		if err := stateFile(path); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	// 只有确认工作目录为空才移除目录本身，遇到额外文件时保留现场。
	if entries, e := os.ReadDir(p.work); e == nil && len(entries) == 0 {
		return os.Remove(p.work)
	}
	return nil
}

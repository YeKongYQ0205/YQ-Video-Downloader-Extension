package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// taskRoot 优先使用任务创建时保存的路径。没有路径字段的旧任务继续使用默认下载目录。
func (p locations) taskRoot(t task) string { return cmp.Or(t.Root, p.root) }

// preference 将保存位置的偏好文件放在 active 之外，避免清理批次时一并清掉。
// 其中只记录一个路径字符串，空字符串代表默认位置。
func (p locations) preference() string {
	return filepath.Join(filepath.Dir(p.work), "folder.json")
}

// loadRoot 在读取偏好前检查目录和文件类型。首次使用没有配置是正常情况，损坏时则返回默认值和错误。
func (p locations) loadRoot() (string, error) {
	if err := p.checkWork(); err != nil {
		return p.root, err
	}
	// Windows 读取期间可能阻止另一个进程替换文件。读写使用同一把短期锁。
	unlock, err := briefLock(p.preference())
	if err != nil {
		return p.root, err
	}
	defer unlock()
	data, err := readStateFile(p.preference(), 256<<10)
	if os.IsNotExist(err) {
		return p.root, nil
	}
	if err != nil {
		return p.root, err
	}
	var root string
	if err := json.Unmarshal(data, &root); err != nil {
		return p.root, err
	}
	if root != "" && !p.safeRoot(root) {
		return p.root, errors.New("invalid saved folder")
	}
	return cmp.Or(root, p.root), nil
}

// saveRoot 先验证实际目标，再用与任务文件相同的临时写入流程更新偏好。
func (p locations) saveRoot(root string) error {
	if err := p.checkWork(); err != nil {
		return err
	}
	if root == p.root {
		root = ""
	} else if err := p.prepareRoot(root); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.work), 0700); err != nil {
		return err
	}
	unlock, err := briefLock(p.preference())
	if err != nil {
		return err
	}
	defer unlock()
	return saveJSON(p.preference(), root)
}

// safeRoot 要求成品目录是规范的绝对路径，且不能落入会被清理的任务目录或分片目录。
func (p locations) safeRoot(root string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || strings.ContainsRune(root, 0) ||
		strings.HasPrefix(root, `\\?\`) || strings.HasPrefix(root, `\\.\`) || strings.HasPrefix(root, `\??\`) {
		return false
	}
	// Win32 会忽略目录名末尾的点和空格。先拒绝可能指向同一路径的别名、设备名与备用数据流，
	// 再比较私有目录。保留普通盘符根目录和常规 UNC 共享。
	for part := range strings.SplitSeq(strings.TrimPrefix(root, filepath.VolumeName(root)), `\`) {
		// 各工具对带扩展名的设备名处理不同，单独检查第一个点之前的名称。
		base, _, _ := strings.Cut(part, ".")
		if base != "" && !filepath.IsLocal(strings.TrimRight(base, " ")) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || strings.ContainsAny(part, invalidFilename) {
			return false
		}
	}
	// 用相对路径判断父子关系，防止仅按字符串前缀误伤名称相似的相邻目录。
	// 同一用户的其他配置也会清理各自的任务目录，整个状态目录都不能用作成品位置。
	for _, private := range []string{filepath.Dir(p.work), p.temp()} {
		rel, err := filepath.Rel(private, root)
		if err == nil && filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}

// prepareRoot 分两次校验用户提供的路径和解析链接后的实际路径，防止间接指向临时目录。
func (p locations) prepareRoot(root string) error {
	if !p.safeRoot(root) {
		return errors.New("invalid destination")
	}
	// 只有内置默认目录允许自动创建。外接盘离线时保留原任务，等待原保存位置恢复。
	if root == p.root {
		if err := os.MkdirAll(root, 0755); err != nil {
			return err
		}
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() || !p.safeRoot(real) {
		return errors.New("unavailable destination")
	}
	return nil
}

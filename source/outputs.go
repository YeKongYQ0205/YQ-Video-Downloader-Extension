package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// 每项有独立的文件清单，和下载器的 .ids 同存同清理。这里只记录批次目录中的
// 文件名和本地属性。不保存完整路径、临时播放地址或下载器提供的其他元数据。
type savedOutput struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

const outputMissing = "未能核对本项成品。请检查保存位置后重试。"
const outputConflict = "同名文件已变化、为空或无法核对来源。请先移走或改名，再重试。"

var errOutputConflict = errors.New(outputConflict)

func savedMedia(ext string) bool {
	return videoFile(ext) || ext == ".ts" || ext == ".m4a" || ext == ".mp3"
}

// 下载器的“不覆盖”也会报告被跳过的原有同名文件。启动前只扫描一次目录，
// 已存在而又没有本项清单的文件不能被认作这一轮刚写入的成品。
func (p locations) existingMedia(t task) (map[string]bool, error) {
	entries, err := os.ReadDir(p.out(t))
	if err != nil {
		return nil, err
	}
	files := make(map[string]bool)
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if savedMedia(filepath.Ext(name)) {
			files[name] = true
		}
	}
	return files, nil
}

func (p locations) receipt(id string, i int) string {
	return filepath.Join(p.parts(id), fmt.Sprintf("%02d.files.json", i+1))
}

// 仅允许普通、非空的单层媒体文件。磁盘记录与工具输出都要走同一校验。
func validOutputName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\:\x00") &&
		savedMedia(strings.ToLower(filepath.Ext(name)))
}

func outputInfo(dir, name string) (savedOutput, error) {
	if !validOutputName(name) {
		return savedOutput{}, errors.New(outputMissing)
	}
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return savedOutput{}, err
	}
	if !info.Mode().IsRegular() || storageLink(info) || info.Size() == 0 {
		return savedOutput{}, errOutputConflict
	}
	return savedOutput{name, info.Size(), info.ModTime().UnixNano()}, nil
}

func (p locations) readOutputs(t task, i int) ([]savedOutput, error) {
	path := p.receipt(t.ID, i)
	raw, err := readStateFile(path, 4<<20)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []savedOutput
	if json.Unmarshal(raw, &out) != nil || len(out) == 0 || len(out) > maxExpandedLinks ||
		(len(t.Selection) != 0 && len(out) != 1) {
		return nil, errors.New(outputMissing)
	}
	return out, nil
}

// 只接收下载器最终移动后的实际文件路径。旧版整批输入可能对应多个文件。
func (p locations) recordOutput(t task, i int, path string) error {
	dir := p.out(t)
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Dir(path), dir) ||
		p.ownedParts(t.ID) != nil || p.prepareRoot(dir) != nil {
		return errors.New(outputMissing)
	}
	file, err := outputInfo(dir, filepath.Base(path))
	if err != nil {
		return err
	}
	files, err := p.readOutputs(t, i)
	if err != nil {
		return err
	}
	for _, old := range files {
		if strings.EqualFold(old.Name, file.Name) {
			if old != file {
				return errOutputConflict
			}
			return nil
		}
	}
	if t.existing[strings.ToLower(file.Name)] {
		return errOutputConflict
	}
	if len(files) >= maxExpandedLinks || (len(t.Selection) != 0 && len(files) != 0) {
		return errors.New(outputMissing)
	}
	return saveJSON(p.receipt(t.ID, i), append(files, file))
}

// 显式勾选的一项只对应一个文件。最终移动回执可能比 .ids 先落盘；
// 此时已有独立的成品证据。旧版整表输入可能一对多，仍需核对归档数量。
func matchesArchive(t task, files, entries int) bool {
	return files == entries || (len(t.Selection) > 0 && files == 1 && entries == 0)
}

// 返回刚核对过的回执，写入历史时不再打开第二次。索引缺失可以恢复，读取失败不能当作缺失。
func (p locations) verifiedOutputs(t task, i int) []savedOutput {
	files, err := p.readOutputs(t, i)
	if err != nil || len(files) == 0 {
		return nil
	}
	entries, err := readArchiveCount(p.archive(t.ID, i))
	if err != nil || !matchesArchive(t, len(files), entries) {
		return nil
	}
	if valid, _ := checkOutputs(p.out(t), files); !valid {
		return nil
	}
	return files
}

// 缺失的成品可重新下载。若其他成品已被替换，或同一文件被重复计数，必须先报告冲突。
func checkOutputs(dir string, files []savedOutput) (bool, error) {
	valid := true
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		if len(files) > 1 {
			key := strings.ToLower(file.Name)
			if seen[key] {
				return false, errOutputConflict
			}
			seen[key] = true
		}
		actual, err := outputInfo(dir, file.Name)
		if os.IsNotExist(err) {
			valid = false
		} else if err != nil || actual != file {
			return false, errOutputConflict
		}
	}
	return valid, nil
}

func (p locations) verifiedCount(t task, i int) int {
	return len(p.verifiedOutputs(t, i))
}

// 过期归档会令下载器直接跳过链接。只隔离归属已核验的本项索引，不动成品、
// 分片或其他项目。仅在已经核验显式勾选的单件成品时返回 true，旧版列表仍需由工具续传。
func (p locations) prepareOutput(t task, i int) (bool, error) {
	count, err := p.checkInputFiles(t, i)
	if err != nil {
		return false, err
	}
	files, err := p.readOutputs(t, i)
	if err != nil {
		return false, err
	}
	if len(files) == 0 && len(t.Selection) != 0 {
		files, err = p.recoverPublished(t, i)
		if err != nil {
			return false, err
		}
	}
	if count == 0 && len(files) == 0 {
		return false, nil
	}
	valid, err := checkOutputs(p.out(t), files)
	if err != nil {
		return false, err
	}
	if valid && matchesArchive(t, len(files), count) {
		return len(t.Selection) > 0 && len(files) == 1, nil
	}
	for _, path := range []string{p.archive(t.ID, i), p.receipt(t.ID, i)} {
		if err := stateFile(path); err != nil {
			return false, err
		}
		backup := fmt.Sprintf("%s.stale-%d", path, time.Now().UnixNano())
		if _, err := os.Lstat(backup); !os.IsNotExist(err) {
			return false, errors.New(outputMissing)
		}
		if err := os.Rename(path, backup); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

// 恢复前与结算前都复核一次。成品丢失时必须同步撤销完成标记，才能真正补下。
func (p locations) verifyFinished(t *task) (count int, changed bool) {
	if !slices.Contains(t.Finished, true) {
		return 0, false
	}
	ready := p.ownedParts(t.ID) == nil && p.prepareRoot(p.out(*t)) == nil
	for i, done := range t.Finished {
		if !done {
			continue
		}
		n := 0
		if ready {
			n = p.verifiedCount(*t, i)
		}
		if n == 0 {
			t.Finished[i] = false
			t.setFailure(i, outputMissing)
			changed = true
		}
		count += n
	}
	return count, changed
}

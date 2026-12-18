//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// 成品移入与正式回执是两次独立的落盘操作。先记下目标卷上待移动文件的身份，
// 仅在本项回执缺失时使用。跨盘时取的是复制后临时文件的标识，不是源卷的标识。
type pendingOutput struct {
	Task   string      `json:"task"`
	Index  int         `json:"index"`
	File   savedOutput `json:"file"`
	Volume uint32      `json:"volume"`
	Number uint64      `json:"number"`
}

func fileIdentity(path string, t task, i int, name string) (pendingOutput, error) {
	if stateFile(path) != nil || !validOutputName(name) {
		return pendingOutput{}, errOutputConflict
	}
	f, err := os.Open(path)
	if err != nil {
		return pendingOutput{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || storageLink(st) || st.Size() == 0 {
		return pendingOutput{}, errOutputConflict
	}
	out := pendingOutput{Task: t.ID, Index: i, File: savedOutput{name, st.Size(), st.ModTime().UnixNano()}}
	var data windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &data) == nil {
		out.Volume = data.VolumeSerialNumber
		out.Number = uint64(data.FileIndexHigh)<<32 | uint64(data.FileIndexLow)
	}
	return out, nil
}

// 调用方已经核验媒体内容。目标存在时保持原样，绝不单凭同名或相同大小接管。
func (p locations) publishOutput(ctx context.Context, t task, i int, src, dst string) error {
	if p.ownedParts(t.ID) != nil || storagePath(filepath.Dir(src)) != nil || stateFile(src) != nil ||
		!strings.EqualFold(filepath.Dir(dst), p.out(t)) || p.prepareRoot(p.out(t)) != nil || !validOutputName(filepath.Base(dst)) {
		return errors.New(outputMissing)
	}
	if len(t.Selection) == 0 {
		// 旧版未展开的整表任务不使用单项回执恢复。
		if err := dyPublish(ctx, src, dst); err != nil {
			return err
		}
		return p.recordOutput(t, i, dst)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		return errOutputConflict
	}
	var expected pendingOutput
	before := func(staged string) error {
		var err error
		expected, err = fileIdentity(staged, t, i, filepath.Base(dst))
		if err != nil {
			return err
		}
		return saveJSON(p.receipt(t.ID, i)+".pending", expected)
	}
	if err := moveMedia(ctx, src, dst, before); err != nil {
		return err
	}
	actual, err := fileIdentity(dst, t, i, filepath.Base(dst))
	if err != nil || actual.File != expected.File || expected.Number != 0 && actual != expected {
		return errOutputConflict
	}
	return p.recordOutput(t, i, dst)
}

// 同名文件被替换（哪怕大小和时间相同）也不能认领。文件系统无法提供稳定标识时，
// 只允许正常提交，异常退出后保留冲突提示，交由用户确认。
func (p locations) recoverPublished(t task, i int) ([]savedOutput, error) {
	path := p.receipt(t.ID, i) + ".pending"
	if storagePath(p.out(t)) != nil {
		return nil, errors.New(outputMissing)
	}
	raw, err := readStateFile(path, 4096)
	if os.IsNotExist(err) {
		return nil, nil
	}
	var pending pendingOutput
	if err != nil || json.Unmarshal(raw, &pending) != nil || pending.Task != t.ID || pending.Index != i || !validOutputName(pending.File.Name) {
		return nil, errors.New(outputMissing)
	}
	name := pending.File.Name
	actual, err := fileIdentity(filepath.Join(p.out(t), name), t, i, name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || pending.Number == 0 || pending != actual {
		return nil, errOutputConflict
	}
	files := []savedOutput{actual.File}
	return files, saveJSON(p.receipt(t.ID, i), files)
}

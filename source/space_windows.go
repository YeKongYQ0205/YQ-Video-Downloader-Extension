package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// 大小来自本机检索结果，不能由浏览器直接给出。旧任务可以没有估算值。
type sizeEstimate struct {
	Bytes     int64 `json:"bytes,omitempty"`
	Estimated bool  `json:"estimated,omitempty"`
	Merge     bool  `json:"merge,omitempty"`
	Direct    bool  `json:"direct,omitempty"` // 仅原始文件的 HEAD 精确长度能与成品直接比较。
}

func (f formatOption) estimate() sizeEstimate {
	return sizeEstimate{Bytes: f.Size, Estimated: f.Estimated, Merge: strings.Contains(f.selector, "+") || f.split}
}

func estimateItem(item itemView, choice int) sizeEstimate {
	if choice == 0 {
		choice = item.Preferred
	}
	if choice > 0 && choice <= len(item.Options) {
		return item.Options[choice-1].estimate()
	}
	// 未解析的目标可能需要合并，按可能同时存在源轨道和成品估算。
	return sizeEstimate{Bytes: item.Size, Estimated: item.Estimated, Merge: !item.direct, Direct: item.direct}
}

type volumeSpace struct {
	id   string
	free uint64
}

// 查询当前用户可用的空间。默认目录和临时目录在首次使用前可以不存在，
// 此时只向上寻找已存在的父目录。离线的自选目录不能退回其父目录。
func readSpace(path string, allowParent bool) (volumeSpace, error) {
	for {
		info, err := os.Stat(path)
		if os.IsNotExist(err) && allowParent && path != filepath.Dir(path) {
			path = filepath.Dir(path)
			continue
		}
		if err != nil {
			return volumeSpace{}, err
		}
		if !info.IsDir() {
			return volumeSpace{}, errors.New("not a directory")
		}
		break
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return volumeSpace{}, err
	}
	dir, err := windows.UTF16PtrFromString(strings.TrimRight(real, `\/`) + `\`)
	if err != nil {
		return volumeSpace{}, err
	}
	var free uint64
	if err := windows.GetDiskFreeSpaceEx(dir, &free, nil, nil); err != nil {
		return volumeSpace{}, err
	}
	// 优先比较卷 GUID，能正确处理同一卷的多个挂载路径。网络共享无 GUID 时按卷名比较。
	id := filepath.VolumeName(real)
	mount := make([]uint16, 32768)
	if windows.GetVolumePathName(dir, &mount[0], uint32(len(mount))) == nil {
		var name [64]uint16
		if windows.GetVolumeNameForVolumeMountPoint(&mount[0], &name[0], uint32(len(name))) == nil {
			id = windows.UTF16ToString(name[:])
		}
	}
	if id == "" {
		return volumeSpace{}, errors.New("unknown volume")
	}
	return volumeSpace{strings.ToLower(id), free}, nil
}

type spacePlan struct {
	OutputNeed uint64 `json:"outputNeed"`
	OutputFree uint64 `json:"outputFree"`
	TempNeed   uint64 `json:"tempNeed"`
	TempFree   uint64 `json:"tempFree"`
	TempFolder string `json:"tempFolder"`
	SharedNeed uint64 `json:"sharedNeed"`
	Same       bool   `json:"same"`
	Estimated  bool   `json:"estimated"`
	Unknown    int    `json:"unknown"`
	Block      string `json:"block,omitempty"`
}

// 总数可能有上千项。异常大的来源数据只会使预算饱和，不能溢出成一个很小的正数。
func addBytes(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}

func peakBytes(items []uint64, n int) uint64 {
	slices.Sort(items)
	var total uint64
	for _, v := range items[max(0, len(items)-n):] {
		total = addBytes(total, v)
	}
	return total
}

func (p locations) measureSpace(t task, probe func(string, bool) (volumeSpace, error)) spacePlan {
	return p.spaceBudget(t, probe, nil)
}

// 仅在恢复已验证过归属的批次时估算可复用分片。换线可能留下同一文件的多个断点，
// 每项至多抵扣最大的一个 .part，不累计不同线路，异盘成品预算始终按完整文件计算。
func (p locations) resumeSpace(t task, probe func(string, bool) (volumeSpace, error)) spacePlan {
	if len(t.Estimates) == 0 || p.ownedParts(t.ID) != nil {
		return p.measureSpace(t, probe)
	}
	return p.spaceBudget(t, probe, partialCredits(p.parts(t.ID), len(t.URLs)))
}

// 新取得的媒体信息只检查当前项，备用线路不能抵扣另一条线路留下的分片。
func (p locations) transferBlock(t task, i int, dir string, e sizeEstimate, ready int64) string {
	if e.Bytes <= 0 {
		return ""
	}
	current := task{Root: t.Root, URLs: []string{t.URLs[i]}, Finished: []bool{false}, Estimates: []sizeEstimate{e}, Naming: t.Naming}
	credit := partialCredits(dir, 1)
	if ready > 0 {
		// 已移入的整条视频轨可以抵扣临时盘占用，不能叠加其他线路的同轨分片。
		credit = map[int]uint64{0: max(uint64(ready), credit[0])}
	}
	return p.spaceBudget(current, readSpace, credit).Block
}

func partialCredits(parts string, count int) map[int]uint64 {
	credit := map[int]uint64{}
	err := filepath.WalkDir(parts, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !strings.HasSuffix(strings.ToLower(d.Name()), ".part") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if storageLink(info) {
			return errors.New("redirected partial")
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 {
			return nil
		}
		i := 0
		if count > 1 {
			rel, err := filepath.Rel(parts, path)
			if err != nil {
				return err
			}
			first, _, ok := strings.Cut(rel, string(filepath.Separator))
			n, err := strconv.Atoi(first)
			if !ok || err != nil || n < 1 || n > count {
				return nil
			}
			i = n - 1
		}
		credit[i] = max(credit[i], uint64(info.Size()))
		return nil
	})
	if err != nil {
		credit = nil
	}
	return credit
}

// 成品需要本批次总量，临时盘按并发上限取可能同时工作的最大几项。
// 同卷时把移动到成品目录的文件只计一次，另算合并时尚未释放的源轨道。
func (p locations) spaceBudget(t task, probe func(string, bool) (volumeSpace, error), credit map[int]uint64) spacePlan {
	s := spacePlan{TempFolder: p.temp()}
	var retained uint64
	var temporary, extra []uint64
	for i, u := range t.URLs {
		if !t.unfinished(i) || i < len(t.Paused) && t.Paused[i] {
			continue
		}
		if i >= len(t.Estimates) || t.Estimates[i].Bytes <= 0 {
			s.Unknown++
			continue
		}
		e := t.Estimates[i]
		size := uint64(e.Bytes)
		remaining := size - min(credit[i], size)
		s.OutputNeed = addBytes(s.OutputNeed, size)
		s.SharedNeed = addBytes(s.SharedNeed, remaining)
		s.Estimated = s.Estimated || e.Estimated
		// 抖音分轨会保留到批次结束。跨盘复制的抖音单轨和自定义命名的暂存成品也留在临时目录。
		if kind, _ := douyinTarget(u); kind != "" || t.Naming != "" {
			retained = addBytes(retained, remaining)
			if e.Merge {
				temporary = append(temporary, size)
				if kind != "" {
					s.SharedNeed = addBytes(s.SharedNeed, size)
				} else {
					extra = append(extra, size)
				}
			}
		} else if e.Merge {
			temporary = append(temporary, size+remaining)
			extra = append(extra, size)
		} else {
			temporary = append(temporary, remaining)
		}
	}
	s.TempNeed = addBytes(retained, peakBytes(temporary, parallelism(t)))
	s.SharedNeed = addBytes(s.SharedNeed, peakBytes(extra, parallelism(t)))
	root := p.taskRoot(t)
	if !p.safeRoot(root) || p.checkTemp() != nil {
		s.Block = "请检查成品和临时目录是否可用。"
		return s
	}
	output, x := probe(root, root == p.root)
	temp, y := probe(p.temp(), true)
	s.OutputFree, s.TempFree = output.free, temp.free
	s.Same = x == nil && y == nil && strings.EqualFold(output.id, temp.id)
	switch {
	case x != nil:
		s.Block = "无法检测成品盘空间，请检查保存位置。"
	case y != nil:
		s.Block = "无法检测临时盘空间，请检查临时目录。"
	case s.Same:
		if min(output.free, temp.free) == 0 || min(output.free, temp.free) < s.SharedNeed {
			s.Block = "成品与临时文件共用的磁盘空间不足，请释放空间或更改保存位置。"
		}
	case output.free == 0 || output.free < s.OutputNeed:
		s.Block = "成品盘空间不足，请释放空间或更改保存位置。"
	case temp.free == 0 || temp.free < s.TempNeed:
		s.Block = "临时盘空间不足，请释放空间或降低并发数。"
	}
	return s
}

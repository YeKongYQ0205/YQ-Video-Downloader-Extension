package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// 每个普通浏览器配置使用独立历史。仅保存近 5000 份已核对成品的指纹和本地回执，
// 不保存链接、账号、播放信息和浏览器 Cookie。隐私窗口既不读取也不记录。
const maxHistory = 5000
const historyWarning = "无法核对本地下载记录，本次重复提醒可能不完整。"

type downloadHistory struct {
	locations
	path string
}

type historyEntry struct {
	Key  string      `json:"key"`
	Root string      `json:"root"`
	ID   string      `json:"id"`
	File savedOutput `json:"file"`
}

func (p locations) history(profile string, incognito bool) downloadHistory {
	h := downloadHistory{locations: p}
	if !incognito && profilePattern.MatchString(profile) {
		h.path = filepath.Join(filepath.Dir(p.work), "history-"+profile+".json")
	}
	return h
}

func historyKey(raw string, index int, cid int64) string {
	// 同一作品换画质仍提醒，BV 调序以 CID 为准。通用链接保留查询串，防止多个视频页面被误合并。
	key := fmt.Sprintf("url:%d:%s", index, raw)
	if id := biliTarget(raw); id != "" {
		switch {
		case strings.HasPrefix(id, "ep"):
			key = "bili:" + id
		case biliBV.MatchString(id) && cid > 0:
			key = fmt.Sprintf("bili:%s:%d", id, cid)
		}
	} else if kind, id := douyinTarget(raw); kind == "video" {
		key = "douyin:" + id
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (t task) historyKey(i int) string {
	var cid int64
	if i < len(t.CIDs) {
		cid = t.CIDs[i]
	}
	return historyKey(t.URLs[i], t.Selection[i], cid)
}

func (h downloadHistory) read() ([]historyEntry, error) {
	if h.path == "" {
		return nil, nil
	}
	if err := h.checkWork(); err != nil {
		return nil, err
	}
	raw, err := readStateFile(h.path, 16<<20)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []historyEntry
	if json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > maxHistory {
		return nil, errors.New(historyWarning)
	}
	// 同一批回执连续存放。仅复用完全相同的路径文本与批次编号的语法检查，不缓存磁盘状态。
	var digest [sha256.Size]byte
	for i, e := range entries {
		if len(e.Key) != 2*len(digest) || e.File.Size <= 0 || !validOutputName(e.File.Name) ||
			(i == 0 || e.ID != entries[i-1].ID) && !idPattern.MatchString(e.ID) ||
			(i == 0 || e.Root != entries[i-1].Root) && !h.safeRoot(e.Root) {
			return nil, errors.New(historyWarning)
		}
		if _, err := hex.Decode(digest[:], []byte(e.Key)); err != nil {
			return nil, errors.New(historyWarning)
		}
	}
	return entries, nil
}

// 预览中同批次常有上千项共用一条目录链。仅在本次预览内合并目录检查，
// 文件仍逐个读取。提交下载时始终重新逐项核对，不使用预览缓存。
func (h downloadHistory) previewDuplicates(t task, selected []int) ([]int, error) {
	dirs := make(map[string]error)
	return h.matchFiles(t, selected, func(dir string) error {
		if err, ok := dirs[dir]; ok {
			return err
		}
		err := storagePath(dir)
		dirs[dir] = err
		return err
	})
}

func (h downloadHistory) duplicates(t task, selected []int) ([]int, error) {
	return h.matchFiles(t, selected, storagePath)
}

// 成品已移走、被修改或经过重解析点时不再提示，也不自动跳过。
func (h downloadHistory) matchFiles(t task, selected []int, checkDir func(string) error) ([]int, error) {
	if h.path == "" || len(t.Selection) == 0 {
		return nil, nil
	}
	entries, err := h.read()
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	byKey := make(map[string][]*historyEntry, len(entries))
	for i := range entries {
		e := &entries[i]
		byKey[e.Key] = append(byKey[e.Key], e)
	}
	order := slices.Clone(selected)
	slices.Sort(order)
	var links []int
	for i, n := range order {
		for _, e := range byKey[t.historyKey(i)] {
			dir := filepath.Join(e.Root, e.ID)
			if checkDir(dir) != nil {
				continue
			}
			if actual, err := outputInfo(dir, e.File.Name); err == nil && actual == e.File {
				links = append(links, n)
				break
			}
		}
	}
	return links, nil
}

// 普通完成和取消后保留的成品都沿用下载回执验证。历史写入失败不改变下载结果。
func (h downloadHistory) remember(t task) error {
	if h.path == "" || len(t.Selection) == 0 || h.ownedParts(t.ID) != nil || storagePath(h.out(t)) != nil {
		return nil
	}
	var fresh []historyEntry
	for i := range t.URLs {
		if t.removed(i) {
			continue
		}
		files := h.verifiedOutputs(t, i)
		if len(files) != 1 {
			continue
		}
		fresh = append(fresh, historyEntry{t.historyKey(i), h.taskRoot(t), t.ID, files[0]})
	}
	if len(fresh) == 0 {
		return nil
	}
	old, err := h.read()
	if err != nil {
		return err
	}
	for _, e := range old {
		if len(fresh) >= maxHistory {
			break
		}
		if e.ID != t.ID {
			fresh = append(fresh, e)
		}
	}
	return saveJSON(h.path, fresh)
}

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// removed 允许旧任务省略删除位图。下标越界时不把未知条目视为已删除。
func (t task) removed(i int) bool { return i >= 0 && i < len(t.Removed) && t.Removed[i] }

// unfinished 只允许操作仍在队列中、尚未完成且没有删除标记的项目。
func (t task) unfinished(i int) bool {
	return i >= 0 && i < len(t.URLs) && !t.Finished[i] && !t.removed(i)
}

// removedCount 统计逻辑删除数量，界面据此调整剩余项数，无需改变原编号。
func (t task) removedCount() int {
	n := 0
	for _, removed := range t.Removed {
		if removed {
			n++
		}
	}
	return n
}

// remove 用独立副本标记删除，先持久化，成功后才替换内存状态。
// 其他项目的下标、文件名前缀、画质和续传索引必须保持对应关系。
func (t *task) remove(p locations, i int) bool {
	if !t.unfinished(i) {
		return false
	}
	next := *t
	next.Removed = make([]bool, len(t.URLs))
	copy(next.Removed, t.Removed)
	next.Removed[i] = true
	if t.failure(i) != "" {
		next.Failures = slices.Clone(t.Failures)
		next.Failures[i] = ""
	}
	if p.save(next) != nil {
		return false
	}
	*t = next
	return true
}

// clearInput 在目标进程退出后清理它独占的分片目录。
// 单项任务与旧版串行任务没有这种分隔，只能等整批结束统一清理。
func (p locations) clearInput(t task, i int) {
	if !t.removed(i) || t.Concurrency == 0 || len(t.URLs) < 2 || p.checkWork() != nil || p.ownedParts(t.ID) != nil {
		return
	}
	// 只允许由受控编号生成相对目录名。先检查目录树，再以该批次的续传目录为根执行操作。
	slot := fmt.Sprintf("%02d", i+1)
	dir := filepath.Join(p.parts(t.ID), slot)
	if checkPartTree(dir, false) != nil {
		return
	}
	root, err := os.OpenRoot(p.parts(t.ID))
	if err != nil {
		return
	}
	defer root.Close()
	_ = root.RemoveAll(slot)
}

// showStopped 根据恢复记录重建暂停或失败的卡片，浏览器重启后仍可逐项恢复或移除。
// 优先沿用最近一帧的信息，未解析过的项目用原始链接生成可辨认的标题。
func (t task) showStopped(v, previous *view) {
	rows := make([]itemView, len(t.URLs))
	previous.copyItems(rows)
	v.copyItems(rows)
	q := &queueSnapshot{waiting: make([]queueEntry, 0, len(t.URLs))}
	v.queue, v.Page = q, 0
	v.Paused, v.Failed = 0, 0
	v.Removed = t.removedCount()
	v.Finished = t.finishedLinks()
	for i := range t.Finished {
		if !t.unfinished(i) {
			continue
		}
		row := &rows[i]
		row.Link, row.Status, row.Speed, row.ETA = i+1, "paused", 0, 0
		row.Message = t.failure(i)
		if row.Message != "" {
			row.Status, v.Status = "failed", "failed"
			if v.Failed == 0 && v.Message == "" {
				v.Message = row.Message
			}
			v.Failed++
		} else {
			v.Paused++
		}
		if row.Title == "" {
			target := videoTarget{url: t.URLs[i]}
			if i < len(t.Selection) {
				target.index = t.Selection[i]
			}
			row.Title = fallbackItem(target).Title
		}
		if len(q.waiting) == 0 {
			v.Link = i + 1
		}
		q.waiting = append(q.waiting, queueEntry{row.Link, row})
	}
	*v = v.forPage(1)
}

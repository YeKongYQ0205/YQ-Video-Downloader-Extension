package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
)

// inspectionUpdate 同时携带输入的原始下标和检索结果。并发请求的完成顺序不能用作显示顺序。
type inspectionUpdate struct {
	number int
	result inspection
}

// videoCatalog 仅属于当前原生消息连接。只有 session 事件循环可以修改目录状态。
// 每轮操作都有独立更新通道，停止后旧协程即使返回，也不会改到新一轮结果。
type videoCatalog struct {
	id        string
	phase     string
	quality   string
	warning   string
	completed int
	total     int
	rows      []candidate
	groups    []inspection
	targets   []int // 局部解析时从作业编号映射回原始行号。
	updates   <-chan inspectionUpdate
	cancel    context.CancelFunc
}

// stop 取消后台探测但保留现有条目，允许用户停止解析后直接下载已选项。
func (c *videoCatalog) stop() {
	if c.cancel != nil {
		c.cancel()
	}
	c.cancel, c.updates = nil, nil
}

// close 用于退回编辑或正式开始下载，旧检索 ID 随之失效。
func (c *videoCatalog) close() {
	c.stop()
	*c = videoCatalog{}
}

// report 发送目录状态，可附带若干行。浏览器根据 ID 和行号把多帧拼回同一列表。
func (c *videoCatalog) report(send func(view), items ...itemView) {
	var targets []int
	if c.phase == "resolving" && c.completed == 0 {
		targets = c.targets
	}
	send(view{Status: "catalog", ID: c.id, Phase: c.phase, Completed: c.completed, Total: c.total,
		Quality: c.quality, Warning: c.warning, Items: items, Targets: targets})
}

// run 依当前阶段选择浅层检索或逐条解析。工作协程只产出结果，避免并发写目录。
func (c *videoCatalog) run(ctx context.Context, p locations, targets []videoTarget, concurrency int) {
	ctx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.completed, c.total = 0, len(targets)
	updates := make(chan inspectionUpdate, maxConcurrency)
	c.updates = updates
	flat, quality := c.phase == "searching", c.quality
	numbers := c.targets
	if !flat {
		ctx = withBiliDetails(ctx, targets)
	}
	go runProbes(ctx, len(targets), concurrency, func(i int) {
		result := inspect(ctx, p, targets[i], flat, quality)
		if len(numbers) > 0 {
			i = numbers[i] - 1
		}
		// 发送也要监听取消信号，否则旧通道被替换后，尚未交付的协程可能永远等待。
		select {
		case <-ctx.Done():
		case updates <- inspectionUpdate{i, result}:
		}
	})
}

// 解析、预检和提交都按原目录顺序处理选中行。不修改请求中的编号，也不接受重复项。
func (c *videoCatalog) orderedLinks(selected []int) []int {
	if len(selected) == 0 || len(selected) > len(c.rows) {
		return nil
	}
	numbers := slices.Clone(selected)
	slices.Sort(numbers)
	if numbers[0] < 1 || numbers[len(numbers)-1] > len(c.rows) || len(slices.Compact(numbers)) != len(numbers) {
		return nil
	}
	return numbers
}

// handle 仅在宿主空闲时接收目录命令。返回 true 表示命令已处理，包含已向界面解释的错误。
func (c *videoCatalog) handle(ctx context.Context, p locations, req request, send func(view), notify func(string)) bool {
	var targets []videoTarget
	switch req.Action {
	case "search":
		if c.id != "" || !validLinks(req.URLs) || !validOptions(req.Concurrency, req.Quality) {
			notify("请使用 1–50 个有效链接，并检查并发数。")
			return true
		}
		c.id, c.phase = newTask(nil).ID, "searching"
		c.groups = make([]inspection, len(req.URLs))
		targets = make([]videoTarget, len(req.URLs))
		// 原始输入一项占一个分组。一个输入可展开多行，也可能没有结果而只返回提示。
		for i, raw := range req.URLs {
			targets[i] = videoTarget{url: raw}
		}
	case "resolve", "edit", "stopResolve":
		if c.id == "" || c.id != req.ID {
			notify("检索结果已过期，请重新检索。")
			return true
		}
		if req.Action == "edit" {
			c.phase = "closed"
			c.report(send)
			c.close()
			return true
		}
		// 停止解析回到已有列表，不再触发首次检索时的自动勾选。
		if req.Action == "stopResolve" {
			if c.phase == "resolving" {
				c.stop()
				c.phase = "results"
			}
			c.report(send)
			return true
		}
		if c.cancel != nil || len(c.rows) == 0 || !validOptions(req.Concurrency, req.Quality) {
			notify("请等待检索完成，并检查画质和并发数。")
			return true
		}
		// 缺少 selected 表示解析全部。空数组、越界或重复编号不能扩大为全表。
		numbers := c.orderedLinks(req.Selected)
		if req.Selected != nil && numbers == nil {
			notify("请重新勾选要解析的视频。")
			return true
		}
		c.phase, c.quality, c.targets = "resolving", req.Quality, numbers
		if len(numbers) == 0 {
			numbers = make([]int, len(c.rows))
			for i := range numbers {
				numbers[i] = i + 1
			}
		}
		targets = make([]videoTarget, 0, len(numbers))
		// 只清理本轮涉及的行。未选项的状态、画质和估计大小保持原样。
		for _, number := range numbers {
			i := number - 1
			targets = append(targets, c.rows[i].target)
			item := &c.rows[i].item
			item.Status, item.Message, item.BiliAccess = "pending", "", ""
			item.Size, item.Height, item.Estimated = 0, 0, false
			item.direct, item.Codec = false, ""
			item.Options, item.Preferred = nil, 0
		}
	default:
		if c.cancel != nil && (req.Action == "defaultFolder" || req.Action == "choose") {
			send(view{Status: "note", Picker: req.Picker, Message: "请等待检索或解析完成后更改下载位置。"})
			return true
		}
		return false
	}
	c.run(ctx, p, targets, req.Concurrency)
	c.report(send)
	return true
}

// receive 分两阶段合并结果。检索等全部分组到齐，解析则每完成一行就更新一行。
func (c *videoCatalog) receive(update inspectionUpdate, send func(view)) {
	c.completed++
	if c.phase == "searching" {
		c.groups[update.number] = update.result
		if c.completed < c.total {
			c.report(send)
			return
		}
		c.stop()
		c.combine()
		// 长列表的缩略图地址会占用消息空间，每帧最多发送 24 行。
		// 最后一帧切换到 results，工作线程才把完整列表交给弹窗。
		for chunk := range slices.Chunk(c.rows, 24) {
			items := make([]itemView, len(chunk))
			for i, row := range chunk {
				items[i] = row.item
			}
			c.report(send, items...)
		}
		c.phase = "results"
		c.completed, c.total = 0, len(c.rows)
		c.report(send)
		return
	}
	// 解析结果必须写回原位置。若按完成顺序追加，用户选中的行号就可能指向别的视频。
	row := &c.rows[update.number]
	result := update.result
	if len(result.rows) != 1 || result.warning != "" {
		row.item.Status, row.item.Message = "error", cmp.Or(result.warning, resolveWarning)
	} else {
		next := result.rows[0].item
		next.Link = row.item.Link
		// 以首次列表中的原始编号为准，避免解析、勾选或跳过旧成品后重新编号。
		next.Series = cmp.Or(row.item.Series, next.Series)
		next.Episode = cmp.Or(row.item.Episode, next.Episode)
		next.Thumbnail = cmp.Or(next.Thumbnail, row.item.Thumbnail)
		next.Format = cmp.Or(next.Format, row.item.Format)
		// 详情缺少时长时用列表时长补估大小。试看项目不能套用正片时长。
		if next.Duration == "" && next.Status != "preview" {
			next.Duration = row.item.Duration
			next.estimateSizes()
		}
		if next.Title == fallbackItem(row.target).Title && row.item.Title != "" {
			next.Title = row.item.Title
		}
		row.item = next
	}
	if c.completed == c.total {
		c.stop()
		c.phase = "resolved"
	}
	c.report(send, row.item)
}

// combine 按输入顺序去重，最后才分配界面行号。去重键同时包含网址和原页面条目序号。
func (c *videoCatalog) combine() {
	// 先收集所有明确指定的单集，再遍历各组。即使整季链接排在单集之前，
	// 重复行也能继承勾选，同时为尚未出现的指定集预留名额。
	requested := make(map[videoTarget]bool)
	for _, group := range c.groups {
		if group.preselect.url != "" {
			requested[group.preselect] = true
		}
	}
	seen := make(map[videoTarget]bool)
	failed := 0
	for i, group := range c.groups {
		if group.warning != "" {
			failed++
			if c.warning == "" {
				c.warning = group.warning
				if len(c.groups) > 1 {
					c.warning = fmt.Sprintf("第 %d 个链接：%s", i+1, c.warning)
				}
			}
		}
		for _, row := range group.rows {
			if seen[row.target] {
				continue
			}
			row.item.Preselected = requested[row.target]
			if row.item.Preselected {
				delete(requested, row.target)
			}
			// 结果上限要计入尚未出现的目标，跳过普通行后仍须继续查找后面的指定集。
			if len(c.rows)+len(requested) >= maxExpandedLinks {
				c.warning = limitWarning
				continue
			}
			seen[row.target] = true
			row.item.Link = len(c.rows) + 1
			c.rows = append(c.rows, row)
		}
	}
	if failed > 1 && c.warning != limitWarning {
		c.warning = fmt.Sprintf("%d 个链接检索不完整。%s", failed, c.warning)
	}
	c.groups = nil
}

// selection 将界面提交的勾选和画质序号转换为任务。拒绝过期结果、重复编号及已知试看项。
func (c *videoCatalog) selection(req request) (task, bool) {
	if c.cancel != nil || c.id == "" || c.id != req.ID {
		return task{}, false
	}
	links := c.orderedLinks(req.Selected)
	n := len(links)
	if n == 0 || len(req.Formats) > n {
		return task{}, false
	}
	// 只访问勾选行。各字段一次分配到位，用同一任务下标写入，跳过重复项后仍能对应。
	t := newTask(make([]string, n))
	t.Expanded, t.Selection, t.Estimates = true, make([]int, n), make([]sizeEstimate, n)
	if len(req.Formats) > 0 {
		t.FormatIDs = make([]string, n)
	}
	if req.Naming != "" {
		t.Naming, t.Names = req.Naming, make([]nameFields, n)
	}
	used := 0
	for i, link := range links {
		row := &c.rows[link-1]
		if row.item.Status == "preview" {
			return task{}, false
		}
		option, manual := req.Formats[link]
		if manual {
			if option < 1 || option > len(row.item.Options) || row.item.Options[option-1].selector == "" {
				return task{}, false
			}
			t.FormatIDs[i] = row.item.Options[option-1].selector
			used++
		}
		t.URLs[i], t.Selection[i] = row.target.url, row.target.index
		t.Estimates[i] = estimateItem(row.item, option)
		if t.Naming != "" {
			t.Names[i] = row.nameFields(link, option)
		}
		if row.target.cid != 0 {
			if t.CIDs == nil {
				t.CIDs = make([]int64, n)
			}
			t.CIDs[i] = row.target.cid
		}
	}
	// 画质键必须全部属于本轮勾选。格式表达式、CID、命名和网址继续走恢复时的完整校验。
	if used != len(req.Formats) || !validQueue(t.URLs) || !t.validSelection() {
		return task{}, false
	}
	t.disambiguate()
	return t, true
}

// validSelection 检查已展开任务的切片长度、格式标识和条目范围，同时接受旧版整批任务。
func (t task) validSelection() bool {
	if !t.validNames() {
		return false
	}
	if len(t.Estimates) > 0 && (len(t.Estimates) != len(t.URLs) || len(t.Selection) != len(t.URLs) ||
		slices.ContainsFunc(t.Estimates, func(e sizeEstimate) bool { return e.Bytes < 0 || e.Bytes > 18e15 })) {
		return false
	}
	if len(t.CIDs) != 0 {
		if len(t.CIDs) != len(t.URLs) || len(t.Selection) != len(t.URLs) {
			return false
		}
		for i, cid := range t.CIDs {
			if cid != 0 && (cid < 1 || cid > maxBiliCID || t.Selection[i] != 0 || !biliBV.MatchString(biliTarget(t.URLs[i]))) {
				return false
			}
		}
	}
	if len(t.Selection) == 0 {
		return len(t.FormatIDs) == 0 // 旧版整批任务不含逐项画质选择。
	}
	if !t.Expanded || len(t.Selection) != len(t.URLs) || (len(t.FormatIDs) > 0 && len(t.FormatIDs) != len(t.URLs)) {
		return false
	}
	return !slices.ContainsFunc(t.FormatIDs, func(id string) bool { return id != "" && !validFormat(id) }) &&
		!slices.ContainsFunc(t.Selection, func(i int) bool { return i < 0 || i > maxExpandedLinks })
}

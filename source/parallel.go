package main

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"sort"
	"sync"
	"time"
)

// itemView 是检索卡片和下载卡片共用的数据。Link 在一份列表内从 1 开始，
// Preselected 只用于初始勾选，Preferred 是从 1 开始的画质选项序号。
type itemView struct {
	direct      bool           // 已通过响应头确认是独立文件，不需要另算合并空间。
	BiliAccess  string         `json:"biliAccess,omitempty"`
	Preselected bool           `json:"preselected,omitempty"`
	Link        int            `json:"link"`
	Title       string         `json:"title,omitempty"`
	Series      string         `json:"series,omitempty"`
	Episode     string         `json:"episode,omitempty"`
	Codec       string         `json:"codec,omitempty"`
	Format      string         `json:"format,omitempty"`
	Thumbnail   string         `json:"thumbnail,omitempty"`
	Duration    string         `json:"duration,omitempty"`
	Source      string         `json:"source,omitempty"`
	Height      int            `json:"height,omitempty"`
	Estimated   bool           `json:"estimated,omitempty"`
	Options     []formatOption `json:"options,omitempty"`
	Preferred   int            `json:"preferred,omitempty"`
	Status      string         `json:"status"`
	Bytes       int64          `json:"bytes,omitempty"`
	Size        int64          `json:"size,omitempty"`
	Speed       int64          `json:"speed,omitempty"`
	ETA         int64          `json:"eta,omitempty"`
	Attempt     int            `json:"attempt"`
	Message     string         `json:"message,omitempty"`
}

// parallelism 限制同时工作的下载项数。兼容旧记录的零值，至少按串行方式运行。
func parallelism(t task) int {
	return max(1, min(t.Concurrency, len(t.URLs), maxConcurrency))
}

// finishedLinks 将固定下标的完成标记还原为界面编号，便于弹窗重开时恢复已保存列表。
func (t task) finishedLinks() []int {
	var ids []int
	for i, done := range t.Finished {
		if done {
			ids = append(ids, i+1)
		}
	}
	return ids
}

// downloadAttempt 封装单次传输。调度器负责重试和取消，具体命令及输出解析由 download.go 处理。
type downloadAttempt func(context.Context, locations, task, int, *view, func(view)) error

// linkUpdate 区分持续上报的进度与最终结果。done 表示已退出，ok 才表示传输成功。
type linkUpdate struct {
	state view
	done  bool
	ok    bool
}

// runInput 独占一个队列项及其下载记录。Completed 在这里仅统计该项，
// 调度器收到更新后才把增量计入整批进度。
func runInput(ctx context.Context, p locations, t task, v view, fetch downloadAttempt, updates chan<- linkUpdate) {
	i := v.Link - 1
	report := func(s view) { updates <- linkUpdate{state: s} }
	ok := false
	// 每次启动都必须发出一次终态，包括等待重试期间被取消的情况，否则并发名额无法归还。
	defer func() { updates <- linkUpdate{state: v, done: true, ok: ok} }()
	// 每项最多尝试三轮，重试间隔可以被暂停或取消打断。这一层与下载工具自身的分片重试独立。
	for pass := 1; pass <= 3 && ctx.Err() == nil; pass++ {
		if pass > 1 {
			v.Status, v.Attempt, v.Message, v.Speed, v.ETA = "retrying", pass, "", 0, 0
			report(v)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		ready, err := p.prepareOutput(t, i)
		if err != nil {
			v.Message = outputMissing
			if errors.Is(err, errOutputConflict) {
				v.Message = outputConflict
			}
			return
		}
		if ready {
			v.Completed, ok = 1, true
			return
		}
		err = fetch(ctx, p, t, i, &v, report)
		// 进程退出后核对该项的实际文件，不能只看归档行数。
		v.Completed = p.verifiedCount(t, i)
		if err == nil && v.Completed > 0 && v.Completed >= v.Total {
			ok = true
			return
		}
		if err == nil {
			v.Message = outputMissing
			return
		}
		// 对有明确原因的非网络错误立即返回，例如授权限制。没有明确消息时仍允许重试。
		if v.Message != "" && !errors.Is(err, errTemporaryDownload) && !errors.Is(err, dyNetwork) {
			return
		}
	}
}

// 暂停和排队卡片会携带标题、封面等信息。限制单帧展示量，不改变真实队列长度。
const maxWaitingItems = 50

// 每个进度快照保留运行项及其余项目的编号，未开始的条目不复制整张卡片。
// 只把用户当前查看的 50 项和全部运行项发给浏览器，不截断原队列。
type queueEntry struct {
	link int
	row  *itemView
}

type queueSnapshot struct {
	active  []itemView
	waiting []queueEntry
}

func (v view) forPage(page int) view {
	q := v.queue
	if q == nil || page > 0 && page == v.Page {
		return v
	}
	v.Waiting, v.PageSize = len(q.waiting), maxWaitingItems
	v.Pages = max(1, (v.Waiting+v.PageSize-1)/v.PageSize)
	v.Page = max(1, min(page, v.Pages))
	first := (v.Page - 1) * v.PageSize
	last := min(first+v.PageSize, v.Waiting)
	v.Items = make([]itemView, 0, len(q.active)+last-first)
	v.Items = append(v.Items, q.active...)
	for _, e := range q.waiting[first:last] {
		if e.row != nil {
			v.Items = append(v.Items, *e.row)
		} else {
			v.Items = append(v.Items, itemView{Link: e.link, Status: "queued"})
		}
	}
	// 小队列维持原来的编号顺序。翻页时把正在下载的项目固定在每页开头。
	if v.Pages == 1 && len(q.active) > 0 && len(q.waiting) > 0 {
		sort.Slice(v.Items, func(i, j int) bool { return v.Items[i].Link < v.Items[j].Link })
	}
	return v
}

// 恢复或停止时保留所有页已有的卡片信息，不用当前可见页覆盖整份队列。
func (v *view) copyItems(rows []itemView) {
	if v == nil {
		return
	}
	items := v.Items
	if v.queue != nil {
		items = v.queue.active
		for _, e := range v.queue.waiting {
			if e.row != nil {
				rows[e.link-1] = *e.row
			}
		}
	}
	for _, item := range items {
		rows[item.Link-1] = item
	}
}

func (s view) item() itemView {
	return itemView{
		Link: s.Link, Title: s.Title, Status: s.Status, Attempt: s.Attempt,
		Format: s.Format, Thumbnail: s.Thumbnail, Duration: s.Duration,
		Bytes: s.Bytes, Size: s.Size, Speed: s.Speed, ETA: s.ETA, Message: s.Message,
	}
}

func snapshot(v view, active map[int]view, waiting []view, pending ...int) view {
	// 等待区是只读快照。集中分配已暂停或失败的卡片，尚未启动的项只存编号。
	q := &queueSnapshot{waiting: make([]queueEntry, 0, len(waiting)+len(pending))}
	v.Paused, v.Failed = 0, 0
	rows := make([]itemView, len(waiting))
	for i, s := range waiting {
		switch s.Status {
		case "paused":
			v.Paused++
		case "failed":
			v.Failed++
		}
		rows[i] = s.item()
		q.waiting = append(q.waiting, queueEntry{s.Link, &rows[i]})
	}
	for _, i := range pending {
		q.waiting = append(q.waiting, queueEntry{link: i + 1})
	}
	if len(waiting) > 0 {
		sort.Slice(q.waiting, func(i, j int) bool { return q.waiting[i].link < q.waiting[j].link })
	}
	v.queue = q
	return v.withActive(active)
}

// 纯进度变化只重建活动项。等待列表可与上一帧共享，已交给会话线程的活动项和可见页不可改写。
func (v view) withActive(active map[int]view) view {
	q := &queueSnapshot{active: make([]itemView, 0, len(active)), waiting: v.queue.waiting}
	v.queue, v.Page, v.Speed = q, 0, 0
	for _, s := range active {
		q.active = append(q.active, s.item())
		v.Speed += s.Speed
		if v.Links == 1 {
			v.Total = s.Total
		}
	}
	if len(q.active) > 1 {
		sort.Slice(q.active, func(i, j int) bool { return q.active[i].Link < q.active[j].Link })
	}
	v = v.forPage(1)
	if len(v.Items) == 0 {
		return v
	}
	// 工具栏只跟随活动项，另一个项目失败或暂停不应改变整批状态。
	lead := v.Items[0]
	if len(q.active) > 0 {
		lead = q.active[0]
		for _, s := range q.active {
			if s.Status == "downloading" {
				lead = s
				break
			}
			if lead.Status == "pausing" {
				lead = s
			}
		}
		if lead.Status == "pausing" {
			lead.Status = "preparing"
		}
	}
	v.Link, v.Title, v.Status, v.Attempt = lead.Link, lead.Title, lead.Status, lead.Attempt
	v.Format, v.Thumbnail, v.Duration = lead.Format, lead.Thumbnail, lead.Duration
	v.Bytes, v.Size, v.ETA = lead.Bytes, lead.Size, lead.ETA
	return v
}

// runDownloads 是队列状态和恢复记录的唯一写入者。它发放并发名额、处理用户控制，
// 并在工作协程全部退出后把最终任务交回 session。
func runDownloads(ctx context.Context, p locations, t task, events chan<- event, fetch downloadAttempt) {
	t.Finished = slices.Clone(t.Finished)
	t.Failures = slices.Clone(t.Failures)
	paused := make([]bool, len(t.URLs))
	copy(paused, t.Paused)
	t.Paused = paused
	v := p.batchView(t, "")
	ok := false
	// 即使初始化目录失败也要归还任务，主循环才能切换到可操作的失败状态。
	defer func() { events <- event{state: v, end: &t, ok: ok} }()
	if p.checkWork() != nil || os.MkdirAll(p.work, 0700) != nil || p.prepareParts(t.ID) != nil {
		v.Message = "无法访问任务数据或续传目录，请检查 D 盘及本地应用数据目录。"
		return
	}
	if p.prepareRoot(p.taskRoot(t)) != nil || os.MkdirAll(v.Folder, 0755) != nil || p.prepareRoot(v.Folder) != nil {
		v.Message = "请检查保存位置是否可用。"
		return
	}
	v.Completed, _ = p.verifyFinished(&t)
	v.Finished = t.finishedLinks()
	// 暂停后原目录可能变更或磁盘已满，只预算这次实际要恢复的项目。
	if v.Completed+t.removedCount() < len(t.URLs) {
		if plan := p.resumeSpace(t, readSpace); plan.Block != "" {
			v.Message = plan.Block
			return
		}
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	limit := parallelism(t)
	updates := make(chan linkUpdate, limit)
	// active 和 cancels 使用从 0 开始的下标。waiting 存放暂停或显式恢复的项，pending 保存尚未启动的下标。
	active := make(map[int]view, limit)
	cancels := make(map[int]context.CancelFunc, limit)
	var waiting []view
	var pending []int
	for i, paused := range t.Paused {
		if !t.unfinished(i) {
			continue
		}
		if paused {
			w := view{Status: "paused", Link: i + 1, Links: len(t.URLs)}
			if msg := t.failure(i); msg != "" {
				w.Status, w.Message = "failed", msg
			}
			waiting = append(waiting, w)
		} else {
			pending = append(pending, i)
		}
	}
	var workers sync.WaitGroup
	// 工作协程只接收执行传输需要的数据，完成标志、暂停标志和操作通道留给调度器。
	inputs := t
	inputs.Finished, inputs.Paused, inputs.Failures, inputs.controls = nil, nil, nil, nil
	var err error
	inputs.existing, err = p.existingMedia(t)
	if err != nil {
		v.Message = "无法核对保存位置中的文件，请检查目录权限。"
		return
	}
	// 写入失败时停止继续派发，避免实际下载进度与可恢复记录继续分离。
	checkpoint := func() {
		if err := p.save(t); err != nil {
			v.Message = "进度写入失败，请检查磁盘空间。"
			stop()
		}
	}
	var frame view
	for {
		// 只有首次派发、用户操作或工作项退出才会产生新的可运行项或空位。
		for frame.queue == nil && ctx.Err() == nil && len(active) < limit {
			// 用户显式恢复的项目优先取得下一个空闲名额，无需等待整条长队列。
			var s view
			if j := slices.IndexFunc(waiting, func(w view) bool { return w.Status == "queued" }); j >= 0 {
				s = waiting[j]
				waiting = slices.Delete(waiting, j, j+1)
			} else if len(pending) > 0 {
				s.Link, s.Links = pending[0]+1, len(t.URLs)
				pending = pending[1:]
			} else {
				break
			}
			i := s.Link - 1
			s.Status, s.Attempt, s.Completed, s.Message = "preparing", 1, 0, ""
			t.setFailure(i, "")
			active[i] = s
			// 每个运行项有独立的取消函数，暂停单项不影响其他任务。取消父上下文则停止整批。
			child, cancel := context.WithCancel(ctx)
			cancels[i] = cancel
			workers.Go(func() { runInput(child, p, inputs, s, fetch, updates) })
		}
		// 无活动项时仍可能有待处理的恢复指令，应先消费这些指令再决定是否退出。
		if len(active) == 0 && (len(waiting) == 0 || len(t.controls) == 0 || ctx.Err() != nil) {
			break
		}
		if ctx.Err() == nil && len(active) > 0 {
			if frame.queue == nil {
				// 只有从检索结果中明确选出的条目才显示排队卡片。旧任务的一条链接可能代表整个列表。
				var upcoming []int
				if len(t.Selection) > 0 {
					upcoming = pending
				}
				frame = snapshot(v, active, waiting, upcoming...)
			} else {
				frame = frame.withActive(active)
			}
			select {
			case events <- event{state: frame}:
			case <-ctx.Done():
			}
		}
		// 取消或写盘失败后继续接收工作协程的终态，防止协程阻塞在发送更新处。
		var u linkUpdate
		select {
		case cmd, open := <-t.controls:
			frame = view{} // 暂停、恢复、移除都可能改变等待项和页数。
			if !open {
				t.controls = nil
				continue
			}
			i := cmd.Link - 1
			if ctx.Err() != nil || !t.unfinished(i) {
				continue
			}
			// 删除先写入恢复记录。活动项必须等子进程退出后再清理，未启动项可以立即移出队列。
			if cmd.Remove {
				if !t.remove(p, i) {
					v.Message = "无法保存任务变更，请重试。"
					stop()
					continue
				}
				v.Removed++
			} else if t.Paused[i] == cmd.Pause && (cmd.Pause || t.failure(i) == "") {
				continue
			}
			if s, running := active[i]; running {
				if cmd.Remove || cmd.Pause {
					s.Status, s.Speed, s.ETA = "pausing", 0, 0
					active[i] = s
					cancels[i]()
				}
			} else if cmd.Remove {
				waiting = slices.DeleteFunc(waiting, func(w view) bool { return w.Link == cmd.Link })
				pending = slices.DeleteFunc(pending, func(n int) bool { return n == i })
				p.clearInput(t, i)
			} else if j := slices.IndexFunc(waiting, func(w view) bool { return w.Link == cmd.Link }); j >= 0 {
				waiting[j].Status, waiting[j].Message = "queued", ""
				t.setFailure(i, "")
				if cmd.Pause {
					waiting[j].Status = "paused"
				}
			} else if j := slices.Index(pending, i); cmd.Pause && j >= 0 {
				pending = slices.Delete(pending, j, j+1)
				waiting = append(waiting, view{Link: cmd.Link, Links: len(t.URLs), Status: "paused"})
			} else {
				continue
			}
			// 删除状态已由 remove 保存，这里只为普通暂停和恢复同步状态。
			if !cmd.Remove {
				t.Paused[i] = cmd.Pause
				checkpoint()
			}
			continue
		case u = <-updates:
		}
		i := u.state.Link - 1
		// 只有经过成品核验的终态才计入整批，下载器的归档进度不能先行记为成功。
		if u.done && u.ok {
			v.Completed += u.state.Completed
		}
		pausing := active[i].Status == "pausing"
		if !u.done {
			// 取消信号发出后可能还有迟到进度，不让旧速度和剩余时间覆盖暂停提示。
			if pausing {
				u.state.Status, u.state.Speed, u.state.ETA = "pausing", 0, 0
			}
			active[i] = u.state
			continue
		}
		frame = view{} // 工作项退出后重新分配名额，下一帧要重建队列。
		cancels[i]()
		delete(cancels, i)
		delete(active, i)
		if t.removed(i) && !u.ok {
			p.clearInput(t, i)
		} else if u.ok {
			// 完成与暂停或删除同时发生时，以已保存成功为准，并撤销相应的删除标记。
			if t.removed(i) {
				t.Removed[i] = false
				v.Removed--
			}
			t.Finished[i], t.Paused[i] = true, false
			v.Finished = t.finishedLinks()
			checkpoint()
		} else if pausing {
			// 原进程和合并子进程已经退出。若退出期间用户又点了恢复，
			// 此时才能重新排队并安全复用分片，避免两个进程同时写同一个文件。
			s := u.state
			s.Status, s.Speed, s.ETA, s.Message = "paused", 0, 0, ""
			if !t.Paused[i] {
				s.Status = "queued"
			}
			waiting = append(waiting, s)
		} else if ctx.Err() == nil {
			// 主动暂停、关闭浏览器都不能当成下载失败。真实失败立即落盘，其他项继续运行。
			s := u.state
			s.Status, s.Speed, s.ETA = "failed", 0, 0
			s.Message = cmp.Or(s.Message, "未保存成功，请核对链接和下载目录后重试。")
			t.setFailure(i, s.Message)
			waiting = append(waiting, s)
			checkpoint()
		}
	}
	// 所有工作协程交回状态后重新统计磁盘记录，最终结果不依赖最后一条进度消息。
	workers.Wait()
	var changed bool
	v.Completed, changed = p.verifyFinished(&t)
	if changed {
		v.Finished = t.finishedLinks()
		checkpoint()
	}
	if ctx.Err() != nil {
		return
	}
	for i, message := range t.Failures {
		if message != "" {
			v.Link, v.Message = i+1, message
			return
		}
	}
	if len(waiting) > 0 {
		v = snapshot(v, active, waiting)
		v.Status = "paused"
		return
	}
	if v.Completed == 0 {
		v.Message = cmp.Or(v.Message, "部分视频未保存成功，请核对链接和下载目录后重试。")
		return
	}
	ok = true
}

// Package main 实现 YQ 的 Windows 本地组件。浏览器进程通过标准输入输出发来命令、接收状态。
// 浏览器只持有当前检索界面，已开始任务的恢复信息由本地组件管理。程序入口见 browser_windows.go。
package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// 输入帧、检索结果、并行任务分别限量。原始输入另有 50 条限制，列表展开后可超过该数量。
const (
	maxFrame         = 512 * 1024
	maxExpandedLinks = 1000
	maxConcurrency   = 8
)

// request 是浏览器发来的命令。Action 决定哪些字段有效，ID 可能指向检索、下载或播放查询。
// Link、Selected 和 Formats 的键使用从 1 开始的界面编号，进入切片前必须校验范围。
type request struct {
	Incognito    bool          `json:"incognito,omitempty"`
	Douyin       *douyinResult `json:"douyin,omitempty"`
	DouyinClient bool          `json:"douyinClient,omitempty"`
	Bili         *biliResult   `json:"bili,omitempty"`
	BiliClient   bool          `json:"biliClient,omitempty"`
	Action       string        `json:"action"`
	ID           string        `json:"id"`
	Link         int           `json:"link"`
	Page         int           `json:"page,omitempty"`
	Picker       int           `json:"picker,omitempty"`
	URLs         []string      `json:"urls"`
	Concurrency  int           `json:"concurrency"`
	Quality      string        `json:"quality"`
	Folder       string        `json:"folder,omitempty"` // 仅核对界面已显示的位置，不能作为写入路径。
	Notify       bool          `json:"notify"`
	Selected     []int         `json:"selected"`
	Formats      map[int]int   `json:"formats"`
	Naming       string        `json:"naming,omitempty"`
	Confirmed    bool          `json:"confirmed"`
	Ticket       int           `json:"ticket,omitempty"`
	Revision     int           `json:"revision,omitempty"`
	Round        int           `json:"round,omitempty"`
	Repeat       string        `json:"repeat,omitempty"`
	Duplicates   []int         `json:"duplicates,omitempty"`
}

// view 是发回扩展的一帧。Status 区分检索、下载、提示和反向播放查询。
// 检索时 Phase 表示进度，Items 可能只包含一批新行或一行更新，不能总按整份列表替换。
type view struct {
	NeedsProfile bool          `json:"needsProfile,omitempty"`
	Douyin       *douyinQuery  `json:"douyin,omitempty"`
	CanDouyin    bool          `json:"canDouyin,omitempty"`
	Bili         *biliQuery    `json:"bili,omitempty"`
	CanBili      bool          `json:"canBili,omitempty"`
	Status       string        `json:"status"`
	ID           string        `json:"id,omitempty"`
	Folder       string        `json:"folder,omitempty"`
	CanChoose    bool          `json:"canChoose,omitempty"`
	CanRefresh   bool          `json:"canRefresh,omitempty"`
	Picker       int           `json:"picker,omitempty"`
	CanSearch    bool          `json:"canSearch,omitempty"`
	CanPlan      bool          `json:"canPlan,omitempty"`
	Plan         *downloadPlan `json:"plan,omitempty"`
	Ticket       int           `json:"ticket,omitempty"`
	Revision     int           `json:"revision,omitempty"`
	Round        int           `json:"round,omitempty"`
	Phase        string        `json:"phase,omitempty"`
	Quality      string        `json:"quality,omitempty"`
	Custom       bool          `json:"custom,omitempty"`
	Warning      string        `json:"warning,omitempty"`
	Title        string        `json:"title,omitempty"`
	Format       string        `json:"format,omitempty"`
	Thumbnail    string        `json:"thumbnail,omitempty"`
	Duration     string        `json:"duration,omitempty"`
	Message      string        `json:"message,omitempty"`
	Links        int           `json:"links,omitempty"`
	Link         int           `json:"link,omitempty"`
	Attempt      int           `json:"attempt,omitempty"`
	Completed    int           `json:"completed"`
	Finished     []int         `json:"finished,omitempty"`
	Removed      int           `json:"removed,omitempty"`
	Paused       int           `json:"paused,omitempty"`
	Failed       int           `json:"failed,omitempty"`
	Page         int           `json:"page,omitempty"`
	Pages        int           `json:"pages,omitempty"`
	PageSize     int           `json:"pageSize,omitempty"`
	Waiting      int           `json:"waiting,omitempty"`
	queue        *queueSnapshot
	Total        int        `json:"total,omitempty"`
	Targets      []int      `json:"targets,omitempty"`
	Bytes        int64      `json:"bytes,omitempty"`
	Size         int64      `json:"size,omitempty"`
	Speed        int64      `json:"speed,omitempty"`
	ETA          int64      `json:"eta,omitempty"`
	Items        []itemView `json:"items,omitempty"`
	Notify       bool       `json:"notify,omitempty"`
}

// locations 分开保存默认下载根目录、当前用户的任务目录和外部工具目录。
// 用户自选目录只改变成品位置，不能用来推导任务记录或续传文件的位置。
type locations struct{ root, work, bin string }

// itemControl 把单项操作交给调度循环，避免会话线程与工作协程同时改写任务。
type itemControl struct {
	Link   int
	Pause  bool
	Remove bool
}

// task 是一批下载的恢复记录。各切片用相同下标对应同一项，删项后也保留原位置。
// controls 仅供进程内通信。bilibili 登录信息和临时媒体地址都不属于这里的持久化数据。
type task struct {
	ID          string `json:"id"`
	Root        string `json:"root,omitempty"`
	Concurrency int    `json:"concurrency,omitempty"`
	Quality     string `json:"quality,omitempty"`
	Notify      bool   `json:"notify,omitempty"`
	Expanded    bool   `json:"expanded,omitempty"`
	// Selection 为 0 表示链接已经指向单个视频，正数表示只取原页面中的指定条目。
	// FormatIDs 只保存格式选择器，续传时再核对对应的流是否仍然可用。
	Selection []int          `json:"selection,omitempty"`
	CIDs      []int64        `json:"cids,omitempty"`
	FormatIDs []string       `json:"formatIDs,omitempty"`
	Estimates []sizeEstimate `json:"estimates,omitempty"`
	Naming    string         `json:"naming,omitempty"`
	Names     []nameFields   `json:"names,omitempty"`
	URLs      []string       `json:"urls"`
	Finished  []bool         `json:"finished"`
	Paused    []bool         `json:"paused,omitempty"`
	Failures  []string       `json:"failures,omitempty"` // 只保留本地化原因，不写入工具输出。
	Removed   []bool         `json:"removed,omitempty"`
	controls  chan itemControl
	existing  map[string]bool // 仅供本轮传输识别原有同名文件，既不写任务也不发给浏览器。
}

// 任务编号也用于拼接目录，恢复时必须拒绝路径分隔符和不符合生成规则的值。
var idPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// validLinks 限制用户一次提交的原始链接数，展开后的队列由 validQueue 单独校验。
func validLinks(urls []string) bool {
	return len(urls) <= 50 && validQueue(urls)
}

// webURL 检查单条网页地址。禁止嵌入账号密码、空白和反斜杠，防止批量输入被拆行或误读。
// 目标域名和媒体来源有额外要求时，由对应站点的处理函数继续检查。
func webURL(raw string) *url.URL {
	if len(raw) > 8192 || strings.ContainsRune(raw, '\\') || strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}) >= 0 {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || len(u.Hostname()) > 253 || strings.HasSuffix(u.Host, ":") ||
		u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil
	}
	return u
}

// 专用站点的媒体地址必须是具有实际路径的 HTTPS 链接，且不接受片段、空域名段或畸形端口。
// 通用输入仍可使用本机地址和自定义端口。
var mediaHost = regexp.MustCompile(`(?i)^[a-z0-9-]{1,63}(\.[a-z0-9-]{1,63})+$`)

func mediaURL(raw string) *url.URL {
	u := webURL(raw)
	if u == nil || u.Scheme != "https" || u.Path == "" || u.Path == "/" || strings.Contains(raw, "#") ||
		!mediaHost.MatchString(u.Hostname()) || u.Host != u.Hostname() && u.Host != u.Hostname()+":443" {
		return nil
	}
	return u
}

// validQueue 同时用于新列表和磁盘恢复，不能只依赖弹窗的输入校验。
func validQueue(urls []string) bool {
	return len(urls) > 0 && len(urls) <= maxExpandedLinks &&
		!slices.ContainsFunc(urls, func(raw string) bool { return webURL(raw) == nil })
}

// validOptions 验证并发数与画质偏好，拒绝把任意文本当成下载器参数。
func validOptions(concurrency int, quality string) bool {
	// 旧任务可能缺少这两个字段，零值和空串保留原兼容含义。
	return concurrency >= 0 && concurrency <= maxConcurrency &&
		(quality == "" || quality == "best" || quality == "1080" || quality == "720")
}

// newTask 用本地时间加随机后缀区分同一秒创建的批次，完成标志与初始链接一一对应。
func newTask(urls []string) task {
	salt := make([]byte, 4)
	rand.Read(salt)
	id := time.Now().Format("20060102-150405-") + hex.EncodeToString(salt)
	return task{ID: id, URLs: urls, Finished: make([]bool, len(urls))}
}

// archive 为每项分配独立的下载记录。不同站点可能都把 video.mp4 当成视频 ID，
// 共用记录会让后一个链接被下载器误判为已完成。
func (p locations) archive(id string, i int) string {
	return filepath.Join(p.parts(id), fmt.Sprintf("%02d.ids", i+1))
}

// out 始终按创建任务时锁定的目录和批次编号定位成品。
func (p locations) out(t task) string { return filepath.Join(p.taskRoot(t), t.ID) }

// save 先验证任务目录，再更新当前浏览器配置的未完成任务记录。
func (p locations) save(t task) error {
	if err := p.checkWork(); err != nil {
		return err
	}
	return saveJSON(filepath.Join(p.work, "task.json"), t)
}

// saveJSON 在目标文件旁写入临时文件，完整写入并成功关闭后才替换旧记录。
// 目录偏好和下载进度共用这条写入路径。
func saveJSON(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return replaceState(name, data)
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

func replaceState(name string, data []byte) error {
	if err := stateFile(name); err != nil {
		return err
	}
	if err := stateFile(name + ".tmp"); err != nil {
		return err
	}
	// 崩溃可能留下同名临时文件。先移除旧目录项再独占新建，避免直接截断硬链接指向的文件。
	tmp := name + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := writeNewFile(tmp, data); err != nil {
		return err
	}
	err := os.Rename(tmp, name)
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// load 将磁盘内容按外部输入处理，只有编号、目录、链接及各状态切片全部匹配才恢复。
func (p locations) load() (task, error) {
	var t task
	if err := p.checkWork(); err != nil {
		return t, err
	}
	file := filepath.Join(p.work, "task.json")
	// 上限为 1000 条最长链接的 JSON 转义、命名和失败记录留出空间。
	b, err := readStateFile(file, 64<<20)
	if err != nil {
		return t, err
	}
	// 兼容旧版省略的 Paused、Removed 等字段。一旦提供，就必须与 URL 数量完全一致。
	if json.Unmarshal(b, &t) != nil || !idPattern.MatchString(t.ID) || !validQueue(t.URLs) ||
		len(t.URLs) != len(t.Finished) || (len(t.Paused) != 0 && len(t.Paused) != len(t.URLs)) || !p.safeRoot(p.taskRoot(t)) ||
		!validOptions(t.Concurrency, t.Quality) || (!t.Expanded && len(t.URLs) > 50) || !t.validSelection() ||
		(len(t.Removed) != 0 && len(t.Removed) != len(t.URLs)) || !t.validFailures() {
		return task{}, errors.New("invalid task")
	}
	return t, nil
}

// readMessage 先读小端序的 4 字节长度并检查上限，再读满一条 JSON 消息。
// 一次管道读取可能只返回部分内容，不能按换行或单次 Read 划分消息。
func readMessage(r io.Reader) (request, error) {
	var n uint32
	var req request
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return req, err
	}
	if n == 0 || n > maxFrame {
		return req, errors.New("invalid message size")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return req, err
	}
	err := json.Unmarshal(b, &req)
	return req, err
}

// writeMessage 将长度前缀和 UTF-8 正文拼成一帧。标准输出仅供通信，调试文本会破坏帧边界。
func writeMessage(w io.Writer, v view) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	out := make([]byte, 4+len(b))
	binary.LittleEndian.PutUint32(out, uint32(len(b)))
	copy(out[4:], b)
	_, err = w.Write(out)
	return err
}

// event 的 end 为空时是中间进度，非空时包含调度器交回的最终任务快照。
// ok 表示整批成功，暂停、失败和取消还要结合会话的停止原因判断。
type event struct {
	state view
	end   *task
	ok    bool
}

// batchView 组合可从磁盘和任务位图重建的统计，进度与速度由运行中的调度器补充。
func (p locations) batchView(t task, status string) view {
	finished := t.finishedLinks()
	return view{Status: status, ID: t.ID, Folder: p.out(t), Links: len(t.URLs),
		Completed: len(finished), Finished: finished, Removed: t.removedCount()}
}

// prepareBatch 只为尚未展开的并行任务补齐列表。先固化顺序和恢复记录，再开始传输。
// 下标决定文件名前缀、分项临时目录及下载记录，重试时重新排序会让分片对应错误。
func prepareBatch(ctx context.Context, p locations, t task, events chan<- event) {
	if !t.Expanded && t.Concurrency > 1 {
		urls, err := expandLinks(ctx, p, t.URLs, t.Concurrency)
		if err != nil || !validQueue(urls) {
			v := view{ID: t.ID, Folder: p.out(t), Links: len(t.URLs), Message: "列表解析未完成，请重试。"}
			events <- event{state: v, end: &t}
			return
		}
		resolved := t
		resolved.URLs, resolved.Finished, resolved.Expanded = urls, make([]bool, len(urls)), true
		if err := p.save(resolved); err != nil {
			v := view{ID: t.ID, Folder: p.out(t), Links: len(t.URLs), Message: "无法保存视频列表，请检查磁盘空间。"}
			events <- event{state: v, end: &t}
			return
		}
		t = resolved
	}
	runDownloads(ctx, p, t, events, attempt)
}

// session 管理一次浏览器连接，串行处理检索、下载、目录选择及播放信息回执。
// 同一个连接最多持有一个活动批次，弹窗关闭与本地连接断开是不同事件。
func session(p locations, owner uintptr, history downloadHistory) {
	// 只有这个循环写标准输出。工作协程投递事件，停止后迟到的进度不能覆盖最终结果。
	page := 1
	send := func(v view) {
		if v.queue != nil {
			v = v.forPage(page)
			page = v.Page
		}
		if writeMessage(os.Stdout, v) != nil {
			os.Exit(0)
		}
	}
	idle := func() view {
		root, prefErr := p.loadRoot()
		s := view{Status: "idle", Folder: root, CanChoose: true, CanRefresh: true, CanSearch: true, CanBili: true, CanDouyin: true, Custom: root != p.root}
		s.CanPlan = true
		if prefErr != nil {
			s.Warning = "无法读取保存位置，当前使用默认目录。请重新选择文件夹。"
		}
		return s
	}
	// 未发现任务时正常待命，存在有效任务时先显示暂停。损坏的记录必须阻止新任务覆盖它。
	t, err := p.load()
	v := idle()
	if err == nil {
		completed, changed := p.verifyFinished(&t)
		v = view{Status: "paused", ID: t.ID, Folder: p.out(t), Links: len(t.URLs), Completed: completed}
		if changed {
			v.Message = outputMissing
		}
		t.showStopped(&v, nil)
	} else if !os.IsNotExist(err) {
		send(view{Status: "blocked", Message: "未完成任务读取失败，请检查本地组件的数据目录。"})
		return
	}
	// 标准输入可能长期阻塞，使用独立协程读命令，让进度、取消和播放查询也能及时返回。
	commands := make(chan request)
	go func() {
		defer close(commands)
		for {
			req, err := readMessage(os.Stdin)
			if err != nil {
				return
			}
			commands <- req
		}
	}()
	events := make(chan event, 16)
	bridge := newBrowserBridge()
	browser := context.Background()
	var catalog videoCatalog
	defer catalog.close()
	var opening chan error
	var cancel context.CancelFunc
	// stop 记录正在等待的停止动作。cleanupTo 记录清理成功后应返回的界面，供清理失败时重试。
	var stop, cleanupTo string
	notify := func(m string) { send(view{Status: "note", Message: m}) }
	// 清理前先统计已保存数，因为清理会移走续传索引。用户已保存的成品不在清理范围内。
	clear := func(target string) {
		saved := v.Completed
		historyErr := history.remember(t)
		if err := p.cleanup(); err != nil {
			cleanupTo = target
			v = view{Status: "cleanup", ID: t.ID, Folder: p.out(t), Completed: saved, Message: "临时文件被占用。关闭占用程序后，请重试清理。"}
			send(v)
			return
		}
		if target == "done" {
			v = view{Status: "done", Folder: p.out(t), Completed: saved, Notify: t.Notify, Finished: t.finishedLinks()}
		} else {
			v = idle()
			v.Message = "任务已取消，已下载的视频已保留。"
		}
		if historyErr != nil {
			v.Warning = "下载记录未能写入，已保存的文件不受影响。"
		}
		t = task{}
		cleanupTo = ""
		send(v)
	}
	// 最后一项删除已落盘而进程意外关闭时，恢复后应直接结算，避免显示空的暂停列表。
	reportStopped := func() {
		// 暂停期间成品也可能被移走。删除最后一项时与正常下载结束时执行相同的复核。
		if t.ID != "" && len(v.Items) == 0 && v.Removed > 0 && v.Completed > 0 {
			completed, changed := p.verifyFinished(&t)
			v.Completed = completed
			if changed {
				v.Status, v.Message = "failed", outputMissing
				if p.save(t) != nil {
					v.Message = "进度写入失败，请检查磁盘空间。"
				}
				t.showStopped(&v, nil)
			}
		}
		switch {
		case t.ID == "" || len(v.Items) > 0:
			send(v)
		case v.Removed == len(t.URLs):
			clear("idle")
		default:
			clear("done")
		}
	}
	reportStopped()
	// 每次启动或恢复都创建新的控制通道和取消上下文，不沿用上一轮尚未消费的指令。
	launch := func() {
		stop = ""
		t.controls = make(chan itemControl, 32)
		var ctx context.Context
		ctx, cancel = context.WithCancel(browser)
		v = p.batchView(t, "preparing")
		send(v)
		go prepareBatch(ctx, p, t, events)
	}
	for {
		select {
		// 播放查询和检索更新与普通命令共用事件循环。未开启检索时，空更新通道会被 select 忽略。
		case query := <-bridge.requests:
			send(query)
		case update := <-catalog.updates:
			catalog.receive(update, send)
		case err := <-opening:
			opening = nil
			if err != nil {
				notify("打开失败，请在资源管理器中查看保存位置。")
			}
		case req, ok := <-commands:
			if !ok {
				// 浏览器断开后先取消传输、等待工作协程交回任务。只有完成或已请求取消时才清理续传数据。
				if cancel == nil {
					return
				}
				cancel()
				for ev := range events {
					if ev.end == nil {
						continue
					}
					if ev.ok || stop == "cancel" {
						_ = history.remember(*ev.end)
						_ = p.cleanup()
					}
					break
				}
				return
			}
			action := req.Action
			// 播放响应的 ID 属于单次查询，必须先分发给等待者，不能拿它与当前下载批次的 ID 比较。
			if action == "biliResult" || action == "douyinResult" {
				if (action == "biliResult") == (req.Bili != nil) {
					bridge.receive(req)
				}
				continue
			}
			if req.BiliClient || req.DouyinClient {
				browser = context.Background()
				if req.BiliClient {
					browser = context.WithValue(browser, biliSessionKey{}, biliPlay(bridge.play))
				}
				if req.DouyinClient {
					browser = context.WithValue(browser, douyinSessionKey{}, douyinPlay(bridge.douyin))
				}
			}
			switch {
			case action == "refreshFolder" && v.Status == "idle":
				// 设置页可在另一浏览器更改偏好后刷新。位置相同就不打断当前输入。
				before := v.Warning
				v = idle()
				if req.Folder != "" && req.Folder != v.Folder && v.Warning == "" {
					v.Warning = "其他窗口已将保存位置更改为 " + v.Folder + "。新批次将使用此位置。"
				}
				if req.Folder != v.Folder || v.Warning != before {
					send(v)
				}
			case action == "open":
				if opening != nil {
					continue
				}
				if v.Status == "idle" {
					current := idle()
					if current.Folder != v.Folder || current.Warning != v.Warning {
						v = current
						send(v)
					}
				}
				if v.Folder == p.root {
					_ = os.MkdirAll(p.root, 0755)
				}
				// 点击时记录浏览器窗口。等待资源管理器就绪不能阻塞下载、暂停或取消。
				opening = make(chan error, 1)
				go func(path string, parent uintptr, done chan<- error) {
					done <- openFolder(path, parent)
				}(v.Folder, pickerOwner(owner), opening)
			case action == "plan":
				if v.Status == "idle" && catalog.id == req.ID && catalog.cancel == nil {
					_, plan := p.review(&catalog, req, v.Folder, history)
					send(req.reply(plan))
				}
			case v.Status == "idle" && catalog.handle(browser, p, req, send, notify):
				continue
			case action == "choose" && v.Status != "idle":
				send(view{Status: "note", Picker: req.Picker, Message: "请等待当前任务结束后更改保存位置。"})
			case v.Status == "idle" && (action == "choose" || action == "defaultFolder"):
				next := p.root
				var pickErr error
				if action == "choose" {
					next, pickErr = pickFolder(idle().Folder, owner)
				}
				v = idle()
				switch {
				case pickErr != nil:
					v.Warning = "无法打开文件夹选择窗口，请重试。"
				case next == "":
					// 取消选择时保持原路径，浏览器端同时保留尚未提交的输入。
				case p.saveRoot(next) != nil:
					v.Warning = "无法保存此位置，请选择其他文件夹或检查目录权限。"
				default:
					v = idle()
				}
				reply := v
				reply.Picker = req.Picker
				send(reply)
			case action == "reset" && t.ID == "":
				v = idle()
				send(v)
			// 先把检索勾选或旧版直接输入转换为固定队列，再检查选项、创建目录并保存任务。
			case t.ID == "" && (action == "start" || action == "startSelected"):
				if action == "start" && (catalog.id != "" || !validLinks(req.URLs)) {
					notify("请输入 1–50 个有效的 http 或 https 链接。")
					continue
				}
				if !validOptions(req.Concurrency, req.Quality) {
					notify("请检查并发数和画质设置。")
					continue
				}
				// 读取共享偏好作为新批次的快照。界面显示过旧路径时保留勾选并提示再次确认。
				// 恢复任务不经过此处，始终使用原任务的 Root。
				v = idle()
				if v.Warning != "" {
					v.Warning = "无法核对当前保存位置。请先在设置中确认下载目录，再开始下载。"
					send(v)
					continue
				}
				if req.Folder != "" && req.Folder != v.Folder {
					v.Warning = "其他窗口已将保存位置更改为 " + v.Folder + "。确认后请再次点击下载。"
					send(v)
					continue
				}
				var nt task
				var plan downloadPlan
				if action == "startSelected" {
					nt, plan = p.review(&catalog, req, v.Folder, history)
					if plan.Confirm {
						send(req.reply(plan))
						continue
					}
				} else {
					nt = newTask(req.URLs)
					nt.Root, nt.Concurrency, nt.Quality, nt.Notify = v.Folder, req.Concurrency, req.Quality, req.Notify
					plan.spacePlan = p.measureSpace(nt, readSpace)
				}
				if plan.Block != "" {
					notify(plan.Block)
					continue
				}
				if p.prepareTemp() != nil {
					notify("无法创建续传目录，请检查 D 盘剩余空间及 YQ_Downloads 文件夹权限。")
					continue
				}
				if p.checkWork() != nil || p.prepareRoot(nt.Root) != nil || os.Mkdir(p.out(nt), 0755) != nil || os.MkdirAll(p.work, 0700) != nil || p.save(nt) != nil {
					notify("新建失败，请检查下载目录权限和剩余空间。")
					continue
				}
				catalog.close()
				page = 1
				t = nt
				launch()
			// 过期界面发来的操作只应收到最新快照。等待停止时也不再接受新的控制命令。
			case req.ID == "" || req.ID != t.ID || stop != "":
				send(v)
			case action == "page":
				page = req.Page
				send(v)
			case cleanupTo != "":
				if action == "clean" {
					clear(cleanupTo)
				}
			case action == "pauseItem" || action == "resumeItem" || action == "removeItem":
				if req.Link < 1 || req.Link > v.Links {
					continue
				}
				i, remove := req.Link-1, action == "removeItem"
				switch {
				case remove && !req.Confirmed:
					notify("请先确认要删除的下载项。")
				// 运行中由调度器拥有任务。控制队列满时提示稍后再试，避免阻塞整个会话。
				case cancel != nil:
					select {
					case t.controls <- itemControl{Link: req.Link, Pause: action == "pauseItem", Remove: remove}:
					default:
						notify("操作过于频繁，请稍后再试。")
					}
				case !t.unfinished(i):
					send(v)
				case remove:
					wasFailure := t.failure(i) != ""
					if !t.remove(p, i) {
						notify("无法保存任务变更，请重试。")
						continue
					}
					p.clearInput(t, i)
					if wasFailure {
						v.Status, v.Message = "paused", ""
					}
					t.showStopped(&v, nil)
					reportStopped()
				// 在已停止的批次里恢复一项时，把其余未完成项标为暂停，防止误启动整批。
				case action == "resumeItem" && (v.Status == "paused" || v.Status == "failed"):
					t.resumeOnly(req.Link)
					launch()
				}
			case (action == "resume" || action == "resumeAll" || action == "retryFailed") && cancel == nil:
				// 旧版的“重试下载”也只能启动失败项。只有显式全部继续才解除混合队列中的暂停。
				if action == "retryFailed" && v.Failed == 0 {
					send(v)
					continue
				}
				if action != "resumeAll" && v.Failed > 0 {
					t.resumeOnly(0)
				} else {
					t.Paused = nil
				}
				launch()
			case action == "cancel" && cancel == nil:
				clear("idle")
			// 先通知界面进入过渡状态，再发出取消信号。真正的清理由结束事件统一决定。
			case cancel != nil && (action == "pause" || action == "cancel"):
				stop, v.Status = action, "pausing"
				if stop == "cancel" {
					v.Status = "cancelling"
				}
				send(v)
				cancel()
			}
		// 中间事件只更新显示。结束事件归还任务所有权，随后根据完成、删除和停止原因决定去向。
		case ev := <-events:
			if ev.end == nil {
				if stop == "" {
					v = ev.state
					send(v)
				}
				continue
			}
			cancel()
			previous := v
			cancel, t, v = nil, *ev.end, ev.state
			switch {
			case t.removedCount() == len(t.URLs):
				clear("idle")
			case ev.ok:
				clear("done")
			case stop == "cancel":
				clear("idle")
			// 保留可重试的项及最后一次错误说明，停止状态不应继续显示过期的传输速度。
			default:
				v.Speed, v.ETA = 0, 0
				if stop == "pause" || v.Status == "paused" {
					v.Status, v.Message = "paused", ""
				} else {
					v.Status = "failed"
				}
				t.showStopped(&v, &previous)
				send(v)
			}
			stop = ""
		}
	}
}

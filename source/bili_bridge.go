package main

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"
)

// 公开接口可在播放信息、单条轨道或直链中返回保护标记。只做拒绝判断，不向下载工具转交。
type biliProtection struct {
	DRM        bool            `json:"is_drm,omitempty"`
	DRMType    int             `json:"drm_type,omitempty"`
	Protection json.RawMessage `json:"content_protection,omitempty"`
}

func (p biliProtection) protected() bool {
	return p.DRM || p.DRMType != 0 || len(p.Protection) != 0 && string(p.Protection) != "null" && string(p.Protection) != "false"
}

// biliQuery 只传递分集或视频标识，以及本次是否用于下载。
// 浏览器自行构造固定地址，不接受本地传入的任意网址、请求头或账号信息。
type biliQuery struct {
	Ep       int64  `json:"ep,omitempty"`
	BVID     string `json:"bvid,omitempty"`
	CID      int64  `json:"cid,omitempty"`
	Download bool   `json:"download,omitempty"`
}

// biliResult 分开表达账号识别结果和本集可用性。已登录也可能只有试看、受保护或无正片权限。
type biliResult struct {
	Access      string
	Preview     bool
	Unavailable bool
	Protected   bool
	Title       string
	Info        biliInfo
}

// biliInfo 对应浏览器筛选后的播放信息，也用于解码公开接口。时长单位为毫秒。
type biliInfo struct {
	biliProtection
	Duration int64 `json:"timelength"`
	Quality  int
	Preview  int `json:"is_preview"`
	Dash     struct {
		Video []biliTrack
		Audio []biliTrack
	}
	Durl []biliDirect
}

// biliTrack 表示一条独立的音频或视频轨道。浏览器做画质探测时可省略临时地址。
type biliTrack struct {
	biliProtection
	ID, Width, Height, Codecid int
	Size, Bandwidth            int64
	Codecs                     string
	URL                        string   `json:"base_url"`
	Backup                     []string `json:"backup_url"`
	URLAlt                     string   `json:"baseUrl,omitempty"`
	BackupAlt                  []string `json:"backupUrl,omitempty"`
}

// biliDirect 用于音视频合在一起的直链，Length 可与正片时长对比检查截短片段。
type biliDirect struct {
	biliProtection
	Length, Size int64
	URL          string
	Backup       []string `json:"backup_url"`
	BackupAlt    []string `json:"backupUrl,omitempty"`
}

// 通过私有上下文键传入当前浏览器的播放查询能力，不在全局保存账号或凭证。
type biliSessionKey struct{}

// biliPlay 约定一次播放查询需要的输入与返回值，测试可提供等价的本地响应。
type biliPlay func(context.Context, biliQuery) biliResult

// browserBridge 为两站的异步查询统一编号。只在当前连接上匹配编号和站点，
// 同时到达的播放查询可以乱序返回，只有 session 主循环会向浏览器写入。
type browserBridge struct {
	requests chan view
	mu       sync.Mutex
	sequence uint64
	pending  map[string]browserWait
}
type browserWait struct {
	kind  string
	reply chan request
}

func newBrowserBridge() *browserBridge {
	return &browserBridge{requests: make(chan view, maxConcurrency), pending: make(map[string]browserWait)}
}

// 先登记再发送，避免极快的结果丢失。排队和回复共用一个超时。
// 接收通道只缓存一次结果，等待者恰好取消时不会阻塞主循环。
func (b *browserBridge) ask(ctx context.Context, q view, limit time.Duration) request {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	reply := make(chan request, 1)
	b.mu.Lock()
	b.sequence++
	q.ID = strconv.FormatUint(b.sequence, 10)
	b.pending[q.ID] = browserWait{q.Status, reply}
	b.mu.Unlock()
	defer func() { b.mu.Lock(); delete(b.pending, q.ID); b.mu.Unlock() }()
	if ctx.Err() != nil {
		return request{}
	}
	select {
	case b.requests <- q:
	case <-ctx.Done():
		return request{}
	}
	select {
	case res := <-reply:
		return res
	case <-ctx.Done():
		// 通知后台提前结束临时标签页。连接已断开时，后台在断开事件中自行清理。
		if q.Douyin != nil {
			select {
			case b.requests <- view{Status: "douyinCancel", ID: q.ID}:
			default:
			}
		}
		return request{}
	}
}

func (b *browserBridge) play(ctx context.Context, q biliQuery) biliResult {
	r := b.ask(ctx, view{Status: "bili", Bili: &q}, 30*time.Second)
	if r.Bili == nil {
		return biliResult{Access: "error"}
	}
	return *r.Bili
}

func (b *browserBridge) douyin(ctx context.Context, q douyinQuery) douyinResult {
	r := b.ask(ctx, view{Status: "douyin", Douyin: &q}, 90*time.Second)
	if r.Douyin == nil {
		return douyinResult{State: "error"}
	}
	return *r.Douyin
}

func (b *browserBridge) receive(req request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w, ok := b.pending[req.ID]
	if !ok || (req.Bili != nil) == (req.Douyin != nil) || (w.kind == "bili") != (req.Bili != nil) {
		return
	}
	delete(b.pending, req.ID)
	w.reply <- req
}

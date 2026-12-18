package main

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// 抖音的作品号超过 JavaScript 安全整数范围。分享、检索、下载和续传始终使用十进制字符串。
const douyinBase = "https://www.douyin.com/video/"
const dyPermission = "请在设置中允许访问抖音网页，再重试。"
const dyMissing = "没有读到可用的视频。请在抖音详情页播放后，点「使用当前页」重新检索。"
const dyChanged = "抖音作品或画质已变化，请重新检索。"

var dyIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
var dyCodePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var dyVideoPattern = regexp.MustCompile(`^/(?:share/)?video/([1-9][0-9]{0,19})/?$`)

// douyinTarget 区分普通网址、抖音单条作品和短链。对已知的非视频页给出明确提示，
// 防止把推荐页、图文或直播间当作通用静态视频列表。
func douyinTarget(raw string) (kind, id string) {
	u := webURL(raw)
	if u == nil {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "www.douyin.com", "douyin.com", "www.iesdouyin.com", "iesdouyin.com", "m.douyin.com", "v.douyin.com":
	case "live.douyin.com":
		return "unsupported", ""
	default:
		return "", ""
	}
	if u.Port() != "" && u.Port() != "443" || u.RawPath != "" {
		return "unsupported", ""
	}
	if host == "v.douyin.com" {
		code := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/")
		if dyCodePattern.MatchString(code) {
			return "short", code
		}
		return "unsupported", ""
	}
	modal := u.Query().Get("modal_id")
	if m := dyVideoPattern.FindStringSubmatch(u.Path); m != nil {
		if modal != "" && modal != m[1] {
			return "unsupported", ""
		}
		return "video", m[1]
	}
	if dyIDPattern.MatchString(modal) && !strings.HasPrefix(u.Path, "/note/") && !strings.HasPrefix(u.Path, "/share/note/") {
		return "video", modal
	}
	return "unsupported", ""
}

// 只跟随已验证的短码。首个带作品号的 Location 即为终点，不访问重定向中的其他站点，
// 不把分享文案附带的追踪参数、账号信息或原始跳转地址交给浏览器。
func douyinExpand(ctx context.Context, code string, transport http.RoundTripper) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	for len(seen) < 4 && dyCodePattern.MatchString(code) && !seen[code] && ctx.Err() == nil {
		seen[code] = true
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://v.douyin.com/"+code+"/", nil)
		if err != nil {
			return ""
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return ""
		}
		resp.Body.Close()
		switch resp.StatusCode {
		case 301, 302, 303, 307, 308:
		default:
			return ""
		}
		next, err := req.URL.Parse(resp.Header.Get("Location"))
		if err != nil || next.Scheme != "https" || next.User != nil || next.Port() != "" {
			return ""
		}
		kind, value := douyinTarget(next.String())
		if kind == "video" {
			return value
		}
		if kind != "short" {
			return ""
		}
		code = value
	}
	return ""
}

// 仅向浏览器查询指定作品。检索与解析阶段只返回摘要和可用的画质，下载阶段才需要临时地址。
type douyinSessionKey struct{}
type douyinPlay func(context.Context, douyinQuery) douyinResult
type douyinQuery struct {
	ID       string `json:"id"`
	Download bool   `json:"download,omitempty"`
}
type douyinResult struct {
	ID, State, Title, Cover string
	Duration                int64 // 毫秒
	Tracks                  []douyinTrack
}
type douyinAudio struct {
	Size   int64
	FileID string
	URLs   []string
}
type douyinTrack struct {
	Width, Height int
	Size, Bitrate int64
	Codec, FileID string
	Split         bool
	NeedAudio     bool // 播放清单明确提供声音时，完整 MP4 也必须带有可用音轨。
	URLs          []string
	Audio         *douyinAudio
}
type douyinPlan struct {
	id       string
	item     itemView
	track    douyinTrack
	duration int64
}

// 两端都限定地址。即便网页中的数据被改写，也不能指示本地组件访问任意主机或本地文件。
func dyTrustedURL(raw string, domains ...string) bool {
	u := mediaURL(raw)
	if u == nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, d := range domains {
		if strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}
func dyMedia(raw string) bool { return dyTrustedURL(raw, "douyinvod.com", "douyinvod.cn") }
func dySources(urls []string) []string {
	var safe []string
	for _, raw := range urls {
		if dyMedia(raw) && !slices.Contains(safe, raw) {
			safe = append(safe, raw)
		}
		if len(safe) == 3 {
			break
		}
	}
	return safe
}

func (f douyinTrack) edge() int { return min(f.Width, f.Height) }
func (f douyinTrack) bytes() int64 {
	if !f.Split {
		return f.Size
	}
	if f.Size == 0 || f.Audio == nil || f.Audio.Size == 0 {
		return 0
	}
	return f.Size + f.Audio.Size
}

// 以画面尺寸标记用户选择。切换线路或临时签名变化后保留同一档，实际分片另按文件身份隔离。
func (f douyinTrack) selector() string { return fmt.Sprintf("dy_%dx%d", f.Width, f.Height) }
func (f douyinTrack) rank() int {
	// 同一尺寸优先保留成品 MP4，再考虑编码兼容性与码率，避免分轨时错误配音。
	n := 0
	if !f.Split {
		n += 2
	}
	if f.Codec == "h264" {
		n++
	}
	return n
}

const dyMaxBytes int64 = 32 << 30

func dyTracks(raw []douyinTrack, download bool) []douyinTrack {
	if len(raw) > 48 {
		return nil
	}
	var tracks []douyinTrack
	for _, f := range raw {
		if f.Width <= 0 || f.Height <= 0 || max(f.Width, f.Height) > 16384 || f.Size < 0 || f.Size > dyMaxBytes || len(f.FileID) > 256 ||
			f.Bitrate < 0 || f.Bitrate > 1_000_000_000 || (f.Codec != "h264" && f.Codec != "h265" && f.Codec != "av1" && f.Codec != "unknown") {
			continue
		}
		if f.Split && (f.Audio == nil || f.Audio.Size < 0 || f.Audio.Size > dyMaxBytes || len(f.Audio.FileID) > 256) {
			continue
		}
		if !f.Split {
			f.Audio = nil
		}
		if download {
			f.URLs = dySources(f.URLs)
			if len(f.URLs) == 0 {
				continue
			}
			if f.Split {
				a := *f.Audio
				a.URLs = dySources(a.URLs)
				if len(a.URLs) == 0 {
					continue
				}
				f.Audio = &a
			}
		} else {
			f.URLs = nil
			if f.Audio != nil {
				f.Audio = &douyinAudio{Size: f.Audio.Size}
			}
		}
		tracks = append(tracks, f)
	}
	sort.SliceStable(tracks, func(i, j int) bool {
		a, b := tracks[i], tracks[j]
		return cmp.Or(a.edge()-b.edge(), a.Width-b.Width, a.Height-b.Height, a.rank()-b.rank(), cmp.Compare(a.Bitrate, b.Bitrate), cmp.Compare(a.Size, b.Size)) > 0
	})
	return slices.CompactFunc(tracks, func(a, b douyinTrack) bool { return a.Width == b.Width && a.Height == b.Height })
}

// 查找作品和选择画质共用相同流程。不会退回通用网页提取器，也不使用其他作品的预加载数据。
func douyinResolve(ctx context.Context, id, quality, choice string, download bool) (douyinPlan, string) {
	var p douyinPlan
	if !dyIDPattern.MatchString(id) {
		return p, dyMissing
	}
	play, ok := ctx.Value(douyinSessionKey{}).(douyinPlay)
	if !ok {
		return p, "请更新 YQ 扩展并在浏览器中重新加载。"
	}
	r := play(ctx, douyinQuery{ID: id, Download: download})
	switch r.State {
	case "permission":
		return p, dyPermission
	case "verify":
		return p, "请在浏览器中打开抖音，按网页提示完成登录或验证后重试。"
	case "protected":
		return p, "这条抖音视频受到保护，无法保存。"
	case "preview":
		return p, "这条抖音视频仅提供试看，无法保存完整视频。"
	case "unavailable":
		return p, "该作品暂不可用，或不是可播放的抖音视频。"
	case "changed":
		return p, dyChanged
	case "ok":
	default:
		return p, dyMissing
	}
	if r.ID != id {
		return p, dyChanged
	}
	if r.Duration < 0 || r.Duration > 3600000000 {
		return p, dyMissing
	}
	tracks := dyTracks(r.Tracks, download)
	if len(tracks) == 0 {
		return p, dyMissing
	}
	index := 0
	if choice != "" {
		index = slices.IndexFunc(tracks, func(f douyinTrack) bool { return f.selector() == choice })
		if index < 0 {
			return p, dyChanged
		}
	} else if quality == "720" || quality == "1080" {
		limit := 1080
		if quality == "720" {
			limit = 720
		}
		for index < len(tracks)-1 && tracks[index].edge() > limit {
			index++
		}
	}
	row := itemView{Title: cmp.Or(cleanTitle(r.Title), "抖音视频 "+id), Source: "抖音", Format: "MP4", Status: "resolved", Preferred: index + 1}
	if validThumbnail(r.Cover) && dyTrustedURL(r.Cover, "douyinpic.com", "douyinpic.cn", "byteimg.com") {
		row.Thumbnail = r.Cover
	}
	if r.Duration > 0 {
		row.Duration = durationLabel(int((r.Duration + 500) / 1000))
	}
	for _, f := range tracks {
		opt := formatOption{selector: f.selector(), Ext: "MP4", Width: f.Width, Height: f.Height, Edge: f.edge(), Size: f.bytes(), Bitrate: int(f.Bitrate / 1000)}
		opt.split = f.Split
		opt.Codec = codecLabel(f.Codec)
		if opt.Size == 0 && r.Duration > 0 && f.Bitrate > 0 {
			opt.Size = f.Bitrate * r.Duration / 8000
			opt.Estimated = true
		}
		row.Options = append(row.Options, opt)
	}
	chosen := row.Options[index]
	row.Height, row.Size, row.Estimated = chosen.Height, chosen.Size, chosen.Estimated
	return douyinPlan{id: id, item: row, track: tracks[index], duration: r.Duration}, ""
}

func douyinInspect(ctx context.Context, kind, id, quality string) inspection {
	if kind == "short" {
		id = douyinExpand(ctx, id, http.DefaultTransport)
		if id == "" {
			return inspection{warning: "抖音短链接未能定位到视频，请在浏览器中打开后点「使用当前页」。"}
		}
	} else if kind != "video" {
		return inspection{warning: "请提供抖音单条视频的分享链接，或在播放时点「使用当前页」。"}
	}
	p, msg := douyinResolve(ctx, id, quality, "", false)
	if msg != "" {
		return inspection{warning: msg}
	}
	return inspection{rows: []candidate{{target: videoTarget{url: douyinBase + id}, item: p.item}}}
}

func douyinPrepare(ctx context.Context, t task, i int) (douyinPlan, string) {
	kind, id := douyinTarget(t.URLs[i])
	if kind != "video" || i < len(t.Selection) && t.Selection[i] != 0 {
		return douyinPlan{}, dyChanged
	}
	choice := ""
	if i < len(t.FormatIDs) {
		choice = t.FormatIDs[i]
	}
	return douyinResolve(ctx, id, t.Quality, choice, true)
}

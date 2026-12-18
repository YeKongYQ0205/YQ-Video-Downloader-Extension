package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// 将试看、受保护、已选画质失效和登录状态不一致分开提示，用户才能判断是换账号还是重新解析。
const biliPreview = "仅可试看，未下载。请在当前浏览器登录有正片观看权限的 bilibili 账号后重新解析。"
const biliProtected = "此视频受保护，无法下载。"
const biliChanged = "当前账号无法获取所选画质，请检查 bilibili 登录状态并重新解析。"
const biliMismatch = "播放请求未识别到 bilibili 登录状态，请在当前浏览器打开视频，确认授权后重新解析。"
const biliPartChanged = "原分 P 已变化或已被移除，请重新检索并确认视频。"
const maxBiliCID = 1<<53 - 1 // 与浏览器端可精确表示的正整数范围一致。

// biliGuest 仅在没有浏览器播放通道或未授权时读取公开播放信息。
// 浏览器已使用登录状态但请求失败时，不能改用游客结果掩盖错误。
func biliGuest(ctx context.Context, q biliQuery) biliResult {
	r := biliResult{Access: "public"}
	// 番剧的播放数据、正片权限和集名分别位于不同子对象中，不能只检查接口返回码。
	if q.Ep > 0 {
		var res struct {
			Code   int
			Result struct {
				Check struct {
					Detail string `json:"play_detail"`
				} `json:"play_check"`
				Type     string   `json:"play_video_type"`
				Info     biliInfo `json:"video_info"`
				Business struct {
					Episode struct {
						Title     string
						LongTitle string `json:"long_title"`
					} `json:"episode_info"`
				} `json:"play_view_business_info"`
			}
		}
		if biliPublic(ctx, fmt.Sprintf("/pgc/player/web/v2/playurl?fnval=12240&ep_id=%d", q.Ep), &res) != nil {
			return biliResult{Access: "error"}
		}
		p := res.Result
		r.Info = p.Info
		r.Title = p.Business.Episode.Title + " " + p.Business.Episode.LongTitle
		r.Preview = p.Check.Detail == "PLAY_PREVIEW" || p.Type == "preview"
		r.Unavailable = res.Code != 0 || p.Check.Detail == "PLAY_NONE" || p.Type == "none"
	} else {
		var res struct {
			Code int
			Data biliInfo
		}
		if biliPublic(ctx, fmt.Sprintf("/x/player/wbi/playurl?bvid=%s&cid=%d&fnval=4048&fourk=1", q.BVID, q.CID), &res) != nil {
			return biliResult{Access: "error"}
		}
		r.Info, r.Unavailable = res.Data, res.Code != 0
	}
	return r
}

// biliRequest 优先使用当前会话注入的浏览器查询函数。只有明确的 public 才允许公开查询。
func biliRequest(ctx context.Context, q biliQuery) biliResult {
	if play, ok := ctx.Value(biliSessionKey{}).(biliPlay); ok {
		r := play(ctx, q)
		if r.Access != "public" {
			return r
		}
	}
	return biliGuest(ctx, q)
}

// biliResolve 是解析与下载共用的权限检查入口。每次尝试都根据页面标识重新找流，
// 恢复记录保留页面、分 P 的 CID 及格式选择器，过期的播放地址不会被复用。
func biliResolve(ctx context.Context, target videoTarget, quality string, download bool) biliPlan {
	id := biliTarget(target.url)
	fail := func(msg string) biliPlan { return biliPlan{item: itemView{Status: "error", Message: msg}} }
	if id == "" {
		return fail(biliFailure)
	}
	// 兼容按列表位置保存的旧任务。整季地址本身不能直接代表一集，序号缺失时要求重新检索。
	if strings.HasPrefix(id, "ss") {
		if target.index < 1 {
			return fail("请重新检索番剧并选择具体集数。")
		}
		list := biliList(ctx, target.url, id)
		if target.index > len(list.rows) {
			return fail(biliMissing)
		}
		target = list.rows[target.index-1].target
		id = biliTarget(target.url)
	}
	q := biliQuery{Download: download}
	row := fallbackItem(target)
	// 番剧通过分集编号定位。普通视频先核对 BV 号和 CID，再请求对应分 P。
	if strings.HasPrefix(id, "ep") {
		q.Ep, _ = strconv.ParseInt(id[2:], 10, 64)
	} else {
		details, _ := ctx.Value(biliDetailsKey{}).(biliDetails)
		lookup := details[id]
		if download || lookup == nil {
			lookup = func() (biliVideo, error) { return biliVideoPage(ctx, id) }
		}
		v, err := lookup()
		if err != nil {
			return fail(biliFailure)
		}
		// 有些普通视频详情页实际指向番剧。只接受重新校验后得到的 ep 标识。
		if target.cid > 0 && (v.Data.BVID != id || v.Data.Redirect != "") {
			return fail(biliPartChanged)
		}
		if strings.HasPrefix(biliTarget(v.Data.Redirect), "ep") {
			return biliResolve(ctx, videoTarget{url: v.Data.Redirect}, quality, download)
		}
		part := biliPart(target.url)
		if part == 0 {
			part = max(target.index, 1)
		}
		// 优先使用 CID，旧记录缺少 CID 时才按原先的分 P 页码定位。
		for _, page := range v.Data.Pages {
			if (target.cid > 0 && page.CID == target.cid) || (target.cid == 0 && page.Page == part) {
				part, q.CID = page.Page, page.CID
				break
			}
		}
		if target.cid > 0 && (q.CID != target.cid || part < 1) {
			return fail(biliPartChanged)
		}
		l := v.list(part)
		if q.CID <= 0 || len(l.rows) != 1 {
			return fail(biliMissing)
		}
		q.BVID = v.Data.BVID
		id = fmt.Sprintf("%s-p%d", q.BVID, part)
		if target.cid > 0 {
			id = fmt.Sprintf("%s-cid%d", q.BVID, q.CID)
		}
		row = l.rows[0].item
	}
	r := biliRequest(ctx, q)
	// 账号页已登录而播放请求未识别登录时，不能将低清游客流当成正常登录结果。
	if r.Access == "mismatch" && !r.Preview {
		return fail(biliMismatch)
	}
	if r.Access != "public" && r.Access != "guest" && r.Access != "login" && r.Access != "unknown" && r.Access != "mismatch" {
		return fail(biliFailure)
	}
	row.BiliAccess = r.Access
	row.Title = cmp.Or(cleanTitle(r.Title), row.Title)
	v := r.Info
	// 优先处理明确试看标志。同时检查单段直链，若其时长不足正片时长且相差超过两秒，按试看处理。
	if r.Preview || v.Preview != 0 || (len(v.Durl) == 1 && v.Durl[0].Length > 0 && v.Durl[0].Length+2000 < v.Duration) {
		row.Status, row.Message, row.Duration = "preview", biliPreview, ""
		if r.Access == "mismatch" {
			row.Message = "仅可试看。" + biliMismatch
		}
		return biliPlan{item: row}
	}
	// 受保护、无权播放和没有可用格式分别在生成下载计划前退出。
	if r.Protected || v.protected() || len(v.Durl) == 1 && v.Durl[0].protected() {
		return fail(biliProtected)
	}
	if r.Unavailable {
		return fail(biliMissing)
	}
	plan := biliPlan{id: id, item: row}
	if v.Duration > 0 && v.Duration < 3600000000 {
		plan.duration = v.Duration
		plan.item.Duration = durationLabel(int(v.Duration / 1000))
	}
	plan.choose(v, quality, download)
	if len(plan.item.Options) == 0 {
		return fail(biliMissing)
	}
	return plan
}

// biliPlan 将可展示的卡片与本次请求的真实轨道分开，后者不随检索结果发回弹窗。
type biliPlan struct {
	duration int64
	id       string
	item     itemView
	formats  map[string]biliVariant
}

// 可用轨道和它的最新估算一起保留，不依赖精简后菜单中的位置。
type biliVariant struct {
	opt   formatOption
	tier  int
	parts []biliFormat
}

// biliFormat 只包含传给下载器的必要媒体字段，不透传接口给出的文件名或任意选项。
// 省略网页地址，避免工具在取流失败时自行按游客身份再次解析页面。
type biliFormat struct {
	ID      string   `json:"format_id"`
	URL     string   `json:"url"`
	Ext     string   `json:"ext"`
	Width   int      `json:"width,omitempty"`
	Height  int      `json:"height,omitempty"`
	Vcodec  string   `json:"vcodec,omitempty"`
	Acodec  string   `json:"acodec,omitempty"`
	Size    int64    `json:"filesize,omitempty"`
	backups []string // 仅在本轮下载内保存，不随 JSON 暴露给其他环节。
}

// 浏览器请求和公开请求都要在本机复核每个地址。每条轨道最多保留一个首选和两个备用节点。
func (f *biliFormat) setURLs(primary string, backup []string) {
	for _, raw := range append([]string{primary}, backup...) {
		u := mediaURL(raw)
		if u == nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if strings.HasSuffix(host, ".bilivideo.com") || strings.HasSuffix(host, ".bilivideo.cn") {
			if f.URL == "" {
				f.URL = raw
			} else if raw != f.URL && !slices.Contains(f.backups, raw) {
				f.backups = append(f.backups, raw)
				if len(f.backups) == 2 {
					break
				}
			}
		}
	}
}

// format 同时生成下载描述和展示元数据。视频标识含档位与编码编号，音频使用独立前缀。
// 接口带宽按比特每秒给出，转换为千比特每秒后才能复用通用估算方法。
func (f biliTrack) format(audio bool) (biliFormat, mediaFormat) {
	id := fmt.Sprintf("b%d-%d", f.ID, f.Codecid)
	v, a, ext := f.Codecs, "none", "mp4"
	if audio {
		id = "a" + strconv.Itoa(f.ID)
		v, a, ext = "none", f.Codecs, "m4a"
	}
	out := biliFormat{ID: id, Ext: ext, Width: f.Width, Height: f.Height, Vcodec: v, Acodec: a, Size: f.Size}
	out.setURLs(f.URL, slices.Concat([]string{f.URLAlt}, f.Backup, f.BackupAlt))
	return out, mediaFormat{ID: id, Ext: ext, Width: f.Width, Height: f.Height, Video: v, Size: float64(f.Size), TBR: float64(f.Bandwidth) / 1000}
}

// choose 仅从响应实际提供的轨道构造菜单。解析时允许省去地址，下载时必须取得有效地址。
func (p *biliPlan) choose(v biliInfo, quality string, download bool) {
	seconds := float64(v.Duration) / 1000
	var audio biliFormat
	var track formatOption
	// 在普通 DASH 音轨中选码率较高的可用项。音视频分离时，缺少可用音轨就不生成静音成品。
	for _, a := range v.Dash.Audio {
		f, media := a.format(true)
		if a.ID <= 0 || a.protected() || a.Codecs == "" || (download && f.URL == "") {
			continue
		}
		m := media.measure(seconds)
		if audio.ID == "" || m.Bitrate > track.Bitrate {
			audio, track = f, m
		}
	}
	p.formats = make(map[string]biliVariant)
	// 相同尺寸优先较高的画质档位，例如 1080P 增强档，再比较码率。
	// 最后用格式标识稳定排序，避免服务端调整轨道顺序后改变选择。
	var variants []biliVariant
	for _, video := range v.Dash.Video {
		f, media := video.format(false)
		if video.ID <= 0 || video.protected() || video.Codecs == "" || video.Width <= 0 || video.Height <= 0 || !media.usable() ||
			audio.ID == "" || (download && f.URL == "") {
			continue
		}
		opt := combineAudio(media.measure(seconds), track)
		variants = append(variants, biliVariant{opt, video.ID, []biliFormat{f, audio}})
	}
	// 没有可配对的 DASH 时，只接受能确定分辨率的单段直链，不把多段中的第一段当整集。
	if len(variants) == 0 && len(v.Durl) == 1 && !v.Durl[0].protected() {
		d := v.Durl[0]
		var f biliFormat
		f.setURLs(d.URL, slices.Concat(d.Backup, d.BackupAlt))
		if download && f.URL == "" {
			return
		}
		height := map[int]int{6: 240, 16: 360, 32: 480, 64: 720, 74: 720, 80: 1080, 112: 1080, 116: 1080, 120: 2160, 127: 4320}[v.Quality]
		if height == 0 {
			return
		}
		id := "d" + strconv.Itoa(v.Quality)
		m := mediaFormat{ID: id, Ext: "mp4", Height: height, Size: float64(d.Size)}
		f.ID, f.Ext, f.Height, f.Size = id, "mp4", height, d.Size
		variants = append(variants, biliVariant{m.measure(seconds), v.Quality, []biliFormat{f}})
	}
	slices.SortStableFunc(variants, func(a, b biliVariant) int {
		return cmp.Or(cmp.Compare(b.opt.Height, a.opt.Height), cmp.Compare(b.opt.Width, a.opt.Width), cmp.Compare(b.tier, a.tier),
			cmp.Compare(b.opt.Bitrate, a.opt.Bitrate), cmp.Compare(a.opt.selector, b.opt.selector))
	})
	limit, _ := strconv.Atoi(quality)
	seen := make(map[[2]int]bool)
	for _, v := range variants {
		opt := v.opt
		key := [2]int{opt.Width, opt.Height}
		if _, ok := p.formats[opt.selector]; ok {
			continue
		}
		// 先保存完整格式映射，再按尺寸压缩菜单。重试时即使同尺寸的首选编码改变，仍能匹配原选择。
		p.formats[opt.selector] = v
		if seen[key] || len(p.item.Options) >= 48 {
			continue
		}
		seen[key] = true
		p.item.Options = append(p.item.Options, opt)
		if p.item.Preferred == 0 && (limit == 0 || opt.Height <= limit) {
			p.item.Preferred = len(p.item.Options)
		}
	}
	if len(p.item.Options) == 0 {
		return
	}
	// 所有可用项都高于偏好上限时，选展示列表中最低的一档，避免返回无效序号。
	if p.item.Preferred == 0 {
		p.item.Preferred = len(p.item.Options)
	}
	opt := p.item.Options[p.item.Preferred-1]
	p.item.Format, p.item.Status = "MP4", "resolved"
	p.item.Height, p.item.Size, p.item.Estimated = opt.Height, opt.Size, opt.Estimated
}

// Windows 上 yt-dlp 的 --load-info-json - 可能按系统代码页读管道，--encoding utf-8 不能保证输入编码。
// 只转义已序列化 JSON 中的非 ASCII 字符，原有引号和反斜杠转义保持不变。补充平面字符用一对 \uXXXX。
func biliStdinJSON(info any) ([]byte, error) {
	data, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(data))
	for _, r := range string(data) {
		switch {
		case r < 0x80:
			out = append(out, byte(r))
		case r <= 0xffff:
			out = fmt.Appendf(out, `\u%04x`, r)
		default:
			hi, lo := utf16.EncodeRune(r)
			out = fmt.Appendf(out, `\u%04x\u%04x`, hi, lo)
		}
	}
	return out, nil
}

// 每轮重新核验本集，线路切换只在本次授权返回的同一组轨道内进行。
func biliDownloads(ctx context.Context, p locations, t task, i int) ([]downloadCommand, string) {
	target := videoTarget{url: t.URLs[i]}
	if i < len(t.Selection) {
		target.index = t.Selection[i]
	}
	if i < len(t.CIDs) {
		target.cid = t.CIDs[i]
	}
	plan := biliResolve(ctx, target, t.Quality, true)
	row := plan.item
	if row.Status != "resolved" {
		return nil, row.Message
	}
	choice := row.Options[row.Preferred-1].selector
	if i < len(t.FormatIDs) && t.FormatIDs[i] != "" {
		choice = t.FormatIDs[i]
	}
	selectedFormat := plan.formats[choice]
	parts := selectedFormat.parts
	if len(parts) == 0 || !validFormat(choice) {
		return nil, biliChanged
	}
	// 正式取流可能首次提供体积；即使跳过预解析也能在传输前检查空间。
	estimate := selectedFormat.opt.estimate()
	// 先尝试首选组合和各轨道的同序号备用节点，再交叉组合，避免一条正常音轨被另一条失效节点拖累。
	nv, na := len(parts[0].backups)+1, 1
	if len(parts) == 2 {
		na += len(parts[1].backups)
	}
	var retryVideo *biliRetryVideo
	if len(parts) == 2 && nv*na > 1 {
		video := parts[0]
		retryVideo = &biliRetryVideo{id: video.ID, codec: codecLabel(video.Vcodec), width: video.Width, height: video.Height, size: video.Size, duration: plan.duration}
	}
	separateRoute := nv*na > 1 || len(t.Estimates) > 0
	var legacyParts []biliLegacyPart
	if separateRoute && t.Naming == "" && len(t.Selection) > 0 {
		legacyParts = biliLegacyParts(t, i, row.Title, parts)
	}
	var commands []downloadCommand
	for shift := 0; shift < min(nv, na); shift++ {
		for index := 0; index < max(nv, na); index++ {
			vi, ai := index%nv, index%na
			if nv >= na {
				ai = (ai + shift) % na
			} else {
				vi = (vi + shift) % nv
			}
			selected := slices.Clone(parts)
			if vi > 0 {
				selected[0].URL = parts[0].backups[vi-1]
			}
			if ai > 0 {
				selected[1].URL = parts[1].backups[ai-1]
			}
			data, err := biliStdinJSON(map[string]any{
				"id": plan.id, "title": row.Title, "extractor": "BiliBili", "extractor_key": "BiliBili",
				"formats": selected, "http_headers": map[string]string{"Referer": biliHome},
				"duration_string": row.Duration,
			})
			if err != nil {
				return nil, biliFailure
			}
			args := append(downloadBase(p, t, i), "--load-info-json", "-", "-f", choice, "--http-chunk-size", "10M")
			if separateRoute {
				// 地址或轨道变化时隔离断点。签名刷新不改变同一资源的断点，不在路径中保留地址。
				h := sha256.New()
				for _, f := range selected {
					u := webURL(f.URL)
					fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\x00%s\x00%s\x00%s\x00", plan.id, f.ID, f.Size, u.Hostname(), u.EscapedPath(), f.Vcodec, f.Acodec)
					if f.Size <= 0 {
						fmt.Fprint(h, u.RawQuery)
					}
				}
				for j, arg := range args {
					if tmp, ok := strings.CutPrefix(arg, "temp:"); ok {
						args[j] = "temp:" + filepath.Join(tmp, fmt.Sprintf("b-%x", h.Sum(nil)[:8]))
					}
				}
			}
			if nv*na > 1 {
				// 由本机负责换线，不让失效节点占满工具默认的多轮重试。
				args[slices.Index(args, "--retries")+1] = "0"
				args[slices.Index(args, "--socket-timeout")+1] = "10"
			}
			commands = append(commands, downloadCommand{
				args: args, payload: data, estimate: estimate, duration: plan.duration,
				retryVideo: retryVideo, legacyParts: legacyParts,
			})
		}
	}
	return commands, ""
}

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 网页地址用于生成稳定的下载目标，接口地址只用于请求元数据和播放信息。
const biliHome = "https://www.bilibili.com/"
const biliAPI = "https://api.bilibili.com"
const biliFailure = "bilibili 请求失败，请在当前浏览器打开原视频，稍后重试。"
const biliMissing = "bilibili 未提供可播放的正片，请检查地区和账号权限。"

// 只匹配标准番剧和视频路径，追踪参数不参与内容标识。分 P 参数另外由 biliPart 处理。
var biliPath = regexp.MustCompile(`^/(?:bangumi/play/((?:ss|ep)[1-9][0-9]{0,14})|video/(BV[0-9A-Za-z]{10}|av[1-9][0-9]{0,15}))/?$`)

// biliTarget 先核对协议、主机和端口，再提取标识。相似域名、查询串中的嵌套网址不能命中。
func biliTarget(raw string) string {
	u := webURL(raw)
	if u == nil || u.Port() != "" {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "www.bilibili.com", "bilibili.com", "m.bilibili.com":
		if m := biliPath.FindStringSubmatch(u.Path); m != nil {
			return cmp.Or(m[1], m[2])
		}
	}
	return ""
}

// biliPublic 只向固定接口域名发送不带浏览器登录状态的请求。
// 公开目录可用于列出分集，但只有播放接口的实际响应能说明这次能否取得正片。
func biliPublic(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, biliAPI+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Referer", biliHome)
	req.Header.Set("User-Agent", "YQVideoBatch/"+appVersion+" (Windows)")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	// 单次往返不跟随重定向。限制超时与响应体大小，避免异常页面长时间占用检索名额。
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bilibili request failed (HTTP %d)", resp.StatusCode)
	}
	const maxBody = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return errors.New(biliFailure)
	}
	return json.Unmarshal(body, out)
}

// biliEpisode 的 ID 用于准确定位分集，Title 可能是数字或特别篇名称，不能当作数组下标。
type biliEpisode struct {
	ID, Duration int64
	Title, Cover string
	LongTitle    string `json:"long_title"`
}

// biliSeason 分开保留本季正片和其他分区。普通整季检索不会顺带选入预告与花絮。
type biliSeason struct {
	Code   int
	Result struct {
		Title       string
		SeasonTitle string `json:"season_title"`
		Episodes    []biliEpisode
		Section     []struct {
			Episodes []biliEpisode
		}
	}
}

// biliCover 只向界面传递符合条件的封面地址，移除无关查询参数及片段。
func biliCover(raw string) string {
	raw = strings.Replace(raw, "http://", "https://", 1)
	if u := webURL(raw); validThumbnail(raw) && u != nil && strings.HasSuffix(u.Hostname(), ".hdslb.com") {
		u.RawQuery, u.Fragment = "", ""
		return u.String()
	}
	return ""
}

// biliRow 生成未解析的卡片。此处记录的时长和标题可在后续播放核验时补全。
func biliRow(raw, title, cover string, seconds int64) candidate {
	target := videoTarget{url: raw}
	item := fallbackItem(target)
	item.Title = cmp.Or(cleanTitle(title), item.Title)
	item.Thumbnail = biliCover(cover)
	if seconds > 0 && seconds < 3600000 {
		item.Duration = durationLabel(int(seconds))
	}
	return candidate{target, item}
}

// linkedExtra 只查找用户明确输入的额外分集。没有元数据时仍保留原 ID，等待播放接口核验。
func (s biliSeason) linkedExtra(id int64) biliEpisode {
	for _, section := range s.Result.Section {
		for _, e := range section.Episodes {
			if e.ID == id {
				return e
			}
		}
	}
	return biliEpisode{ID: id}
}

// list 将整季和单集入口统一展开为正片列表。current 为 0 表示整季，不指定默认勾选项。
func (s biliSeason) list(current int64) inspection {
	var result inspection
	add := func(e biliEpisode) {
		if len(result.rows) == maxExpandedLinks {
			result.warning = limitWarning
			if e.ID != current || result.preselect.url != "" {
				return
			}
			// 当列表达到上限且目标集还没出现时，把末尾位置让给用户明确请求的分集。
			result.rows = result.rows[:maxExpandedLinks-1]
		}
		raw := fmt.Sprintf("%sbangumi/play/ep%d", biliHome, e.ID)
		// 统一生成不带跟踪参数的 ep 链接，确保从整季和单集进入时可按同一目标去重。
		row := biliRow(raw, e.Title+" "+e.LongTitle, e.Cover, e.Duration/1000)
		row.item.Series = cleanTitle(cmp.Or(s.Result.Title, s.Result.SeasonTitle))
		row.item.Episode = cleanTitle(e.Title)
		if e.ID == current {
			result.preselect = row.target
		}
		result.rows = append(result.rows, row)
	}
	for _, e := range s.Result.Episodes {
		if e.ID > 0 {
			add(e)
		}
	}
	// 特别篇可能只出现在附加分区。保留正片列表，只在末尾补上明确指定的那一集。
	// 若整季信息暂时不可用，则显示警告并保留原单集，不能悄悄选中第一集。
	if current > 0 && result.preselect.url == "" {
		if len(result.rows) == 0 {
			result.warning = "未能获取整季列表，暂时只显示链接中的单集。请稍后重新检索。"
		}
		add(s.linkedExtra(current))
	}
	if len(result.rows) == 0 {
		result.warning = biliMissing
	}
	return result
}

// biliVideo 中的 Page 是用户看到的分 P 编号，CID 是播放接口需要的内容标识。
type biliVideo struct {
	Code int
	Data struct {
		Title, BVID, Pic string
		Redirect         string `json:"redirect_url"`
		Pages            []struct {
			Page          int
			CID, Duration int64
			Part          string
		}
	}
}

var biliBV = regexp.MustCompile(`^BV[0-9A-Za-z]{10}$`)

// 仅在一轮解析中共享同一 BV 的公开投稿详情。启动协程前构建只读映射。
// 播放权限、各 CID 的查询和正式下载不共用这个缓存。
type biliDetailsKey struct{}
type biliDetails map[string]func() (biliVideo, error)

func withBiliDetails(ctx context.Context, targets []videoTarget) context.Context {
	details := make(biliDetails)
	for _, target := range targets {
		id := biliTarget(target.url)
		if !biliBV.MatchString(id) || details[id] != nil {
			continue
		}
		details[id] = sync.OnceValues(func() (biliVideo, error) { return biliVideoPage(ctx, id) })
	}
	return context.WithValue(ctx, biliDetailsKey{}, details)
}

// biliVideoPage 接受 BV 号或 av 号，后续统一使用接口返回并校验过的 BV 号。
func biliVideoPage(ctx context.Context, id string) (biliVideo, error) {
	key := "bvid=" + id
	if strings.HasPrefix(id, "av") {
		key = "aid=" + id[2:]
	}
	var video biliVideo
	err := biliPublic(ctx, "/x/web-interface/view?"+key, &video)
	if err != nil || video.Code != 0 || !biliBV.MatchString(video.Data.BVID) {
		return video, errors.New(biliFailure)
	}
	return video, nil
}

// biliPart 返回正整数表示指定分 P，0 表示没有指定，负数表示参数无效。
func biliPart(raw string) int {
	p := webURL(raw).Query().Get("p")
	if p == "" {
		return 0
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 {
		return -1
	}
	return n
}

// list 处理普通视频。未指定分 P 时列出合法条目，指定时仅保留匹配项，不套用番剧勾选规则。
func (v biliVideo) list(part int) inspection {
	var result inspection
	for _, e := range v.Data.Pages {
		if e.CID <= 0 || e.CID > maxBiliCID || e.Page < 1 || part != 0 && part != e.Page {
			continue
		}
		if len(result.rows) == maxExpandedLinks {
			result.warning = limitWarning
			break
		}
		raw, title := biliHome+"video/"+v.Data.BVID, v.Data.Title
		if len(v.Data.Pages) > 1 {
			raw += fmt.Sprintf("?p=%d", e.Page)
			title += fmt.Sprintf(" P%d %s", e.Page, e.Part)
		}
		row := biliRow(raw, title, v.Data.Pic, e.Duration)
		row.item.Series, row.item.Episode = cleanTitle(v.Data.Title), strconv.Itoa(e.Page)
		row.target.cid = e.CID
		result.rows = append(result.rows, row)
	}
	if len(result.rows) == 0 {
		result.warning = biliMissing
	}
	return result
}

// biliList 根据输入类型选择查询参数。番剧两个入口使用同一列表接口，只有 ep 携带默认选择。
func biliList(ctx context.Context, raw, id string) inspection {
	if strings.HasPrefix(id, "ep") || strings.HasPrefix(id, "ss") {
		key := "season_id="
		var ep int64
		if id[:2] == "ep" {
			key = "ep_id="
			ep, _ = strconv.ParseInt(id[2:], 10, 64)
		}
		var s biliSeason
		// 整季查询失败时不能猜测分集。单集输入仍有可用的稳定编号，可显示原单集和提示。
		if err := biliPublic(ctx, "/pgc/view/web/season?"+key+id[2:], &s); err != nil || s.Code != 0 {
			if ep == 0 {
				return inspection{warning: biliFailure}
			}
			return biliSeason{}.list(ep)
		}
		return s.list(ep)
	}
	video, err := biliVideoPage(ctx, id)
	if err != nil {
		return inspection{warning: biliFailure}
	}
	if dest := biliTarget(video.Data.Redirect); strings.HasPrefix(dest, "ep") {
		return biliList(ctx, video.Data.Redirect, dest)
	}
	return video.list(biliPart(raw))
}

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// 公开接口与浏览器查询遵循相同限制。合法 JSON 后的多余对象或超大尾部不能被忽略。
func TestBiliPublicResponseBoundaries(t *testing.T) {
	before := http.DefaultTransport
	defer func() { http.DefaultTransport = before }()
	for _, suffix := range []string{"{}", strings.Repeat(" ", 8<<20)} {
		http.DefaultTransport = dyTestHTTP(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}" + suffix))}, nil
		})
		if err := biliPublic(t.Context(), "/test", &biliInfo{}); err == nil {
			t.Error("accepted trailing content or an oversized public response")
		}
	}
}

func TestBiliDirectProtection(t *testing.T) {
	before := http.DefaultTransport
	defer func() { http.DefaultTransport = before }()
	for _, flag := range []string{`"is_drm":true`, `"drm_type":1`, `"content_protection":{}`} {
		body := `{"quality":80,"durl":[{"url":"https://edge.bilivideo.com/clip.mp4",` + flag + `}]}`
		// 直接从公开传输层提供响应，不接触站点。
		http.DefaultTransport = dyTestHTTP(func(*http.Request) (*http.Response, error) {
			response := `{"code":0,"result":{"video_info":` + body + "}}"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
		})
		plan := biliResolve(t.Context(), videoTarget{url: ep34489}, "best", true)
		if plan.item.Status != "error" || len(plan.formats) != 0 {
			t.Error("protected direct media entered the download plan", flag)
		}
	}
}

func TestMediaAddressBoundaries(t *testing.T) {
	for _, pattern := range []string{"https://edge.%s/", "https://edge.%s/v#fragment", "https://edge.%s/v#",
		"https://.edge.%s/v", "https://bad..edge.%s/v", "https://edge.%s:/v", "https://edge.%s/v\u2028more"} {
		var f biliFormat
		f.setURLs(strings.Replace(pattern, "%s", "bilivideo.com", 1), nil)
		if f.URL != "" || dyMedia(strings.Replace(pattern, "%s", "douyinvod.com", 1)) {
			t.Errorf("accepted invalid media address %q", pattern)
		}
	}
	var f biliFormat
	f.setURLs("https://edge.bilivideo.com:443/视频.m4s?part=1", nil)
	if f.URL == "" || !dyMedia("https://v1-a.b.douyinvod.cn/path/item.mp4?x=1") {
		t.Fatal("rejected valid media addresses")
	}
}

// 整季样例保留分享参数，单集使用标准路径，用来确认两种入口能归到同一列表。
const ss1177 = "https://www.bilibili.com/bangumi/play/ss1177?spm_id_from=333.337.0.0"
const ep34489 = "https://www.bilibili.com/bangumi/play/ep34489"

func TestBiliDisplayName(t *testing.T) {
	for _, text := range []string{biliPreview, biliChanged, biliMismatch, biliFailure, biliMissing} {
		if !strings.Contains(text, "bilibili ") {
			t.Errorf("站点名称未统一，%s", text)
		}
	}
	// 已有任务只在显示失败原因时统一名称，不改写原来的记录。
	legacy := "请检查 B 站登录状态"
	b := task{Failures: []string{legacy, "B站请求失败", "临时空间不足"}}
	if b.failure(0) != "请检查 bilibili 登录状态" || b.failure(1) != "bilibili 请求失败" ||
		b.failure(2) != "临时空间不足" || b.Failures[0] != legacy {
		t.Fatal("旧任务的提示显示异常")
	}
}

// 同时挂起多个浏览器请求并打乱应答顺序，验证按请求号分发且已取消的请求不能继续使用。
func TestBiliBrowserRoundTrip(t *testing.T) {
	b := newBrowserBridge()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	out := make(chan biliResult, 2)
	go func() { out <- b.play(ctx, biliQuery{Ep: 34489}) }()
	first := <-b.requests
	go func() { out <- b.play(ctx, biliQuery{Ep: 34500, Download: true}) }()
	second := <-b.requests
	if first.ID == second.ID || first.Status != "bili" || first.Bili.Ep != 34489 || !second.Bili.Download {
		t.Fatal("lost request identity")
	}
	b.receive(request{ID: second.ID, Bili: &biliResult{Access: "login", Preview: true}})
	if reply := <-out; !reply.Preview {
		t.Fatal("out-of-order reply lost")
	}
	b.receive(request{ID: second.ID, Bili: &biliResult{Access: "login"}})
	cancel()
	if reply := <-out; reply.Access == "login" {
		t.Fatal("accepted cancelled request")
	}
	b.receive(request{ID: first.ID, Bili: &biliResult{Access: "login"}})
}

// 核对支持的页面形式和规范地址，防止其他域名或畸形标识进入带登录状态的播放流程。
func TestBiliTarget(t *testing.T) {
	for raw, want := range map[string]string{
		ss1177: "ss1177", ep34489: "ep34489", "https://m.bilibili.com/video/BV1GJ411x7h7?p=3": "BV1GJ411x7h7",
		"https://bilibili.com/video/av123": "av123", "https://www.bilibili.com.bad.test/bangumi/play/ep1": "",
		"https://www.bilibili.com:9000/bangumi/play/ep1": "", "https://other.test/?url=" + ep34489: "",
		"https://www.bilibili.com@other.test/bangumi/play/ep2": "", "https://www.bilibili.com/bangumi/play/ep2/junk": "",
	} {
		if got := biliTarget(raw); got != want {
			t.Errorf("%q -> %q, want %q", raw, got, want)
		}
	}
}

// 检查整季和单集入口都按同一季的顺序返回剧集，单集入口不能只留下当前条目。
func TestBiliSeason(t *testing.T) {
	var s biliSeason
	if err := json.Unmarshal([]byte(`{"result":{"episodes":[{"id":34489,"title":"1","long_title":"第一话","duration":1450000},{"id":34500,"title":"12","badge":"会员","duration":1449661}]}}`), &s); err != nil {
		t.Fatal(err)
	}
	all := s.list(0)
	if len(all.rows) != 2 || all.rows[0].target.url != ep34489 || all.rows[1].item.Duration != "24:09" || all.rows[0].item.Title != "1 第一话" {
		t.Fatal("season entries")
	}
	if byEpisode := s.list(34500); len(byEpisode.rows) != 2 || byEpisode.rows[0].target.url != ep34489 ||
		byEpisode.rows[1].target.url != "https://www.bilibili.com/bangumi/play/ep34500" {
		t.Fatalf("episode link must keep both episodes in season order, got %d", len(byEpisode.rows))
	}
}

// 通过实际发往扩展的消息统计预选结果，覆盖目录合并、分块发送和字段序列化。
func episodeChoices(t *testing.T, groups ...inspection) (videoCatalog, []int) {
	t.Helper()
	c := videoCatalog{id: "show", phase: "searching", total: len(groups), groups: make([]inspection, len(groups))}
	var selected []int
	for i := len(groups) - 1; i >= 0; i-- {
		c.receive(inspectionUpdate{i, groups[i]}, func(v view) {
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var sent struct {
				Items []struct {
					Link        int
					Preselected bool
				}
			}
			if err := json.Unmarshal(data, &sent); err != nil {
				t.Fatal(err)
			}
			for _, row := range sent.Items {
				if row.Preselected {
					selected = append(selected, row.Link)
				}
			}
		})
	}
	return c, selected
}

// 覆盖整季、多个单集和顺序不同的混合输入。合并同一集时保留显式请求的勾选意图。
func TestBiliEpisodeSelection(t *testing.T) {
	var s biliSeason
	if err := json.Unmarshal([]byte(`{"result":{"episodes":[{"id":34489,"title":"1"},{"id":34500,"title":"12"},{"id":35555,"title":"SP"}]}}`), &s); err != nil {
		t.Fatal(err)
	}
	season, current := s.list(0), s.list(34500)
	const ep12 = "https://www.bilibili.com/bangumi/play/ep34500"
	for _, test := range []struct {
		name   string
		groups []inspection
		want   []int
	}{
		{"season", []inspection{season}, nil},
		{"middle episode", []inspection{current}, []int{2}},
		{"season then episode", []inspection{season, current}, []int{2}},
		{"episode then season", []inspection{current, season}, []int{2}},
		{"multiple episodes", []inspection{current, s.list(34489), current}, []int{1, 2}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, selected := episodeChoices(t, test.groups...)
			if len(c.rows) != 3 || !slices.Equal(selected, test.want) {
				t.Fatalf("rows=%d selected=%v, want 3 rows selected=%v", len(c.rows), selected, test.want)
			}
			if len(selected) == 1 {
				task, ok := c.selection(request{ID: c.id, Selected: selected})
				if !ok || !slices.Equal(task.URLs, []string{ep12}) {
					t.Fatal("auto selection did not queue only the requested episode")
				}
			}
		})
	}
}

// 请求的集数不在正片中时仍应可选。整季查询失败时保留原单集并给出可见警告。
func TestBiliUnlistedEpisode(t *testing.T) {
	var s biliSeason
	if err := json.Unmarshal([]byte(`{"result":{"episodes":[{"id":34489,"title":"1"}]}}`), &s); err != nil {
		t.Fatal(err)
	}
	c, picks := episodeChoices(t, s.list(34500))
	if len(c.rows) != 2 || c.rows[0].target.url != ep34489 || !slices.Equal(picks, []int{2}) ||
		c.rows[1].target.url != "https://www.bilibili.com/bangumi/play/ep34500" {
		t.Fatalf("missing special / wrong selection: rows=%d picks=%v", len(c.rows), picks)
	}
	c, picks = episodeChoices(t, biliSeason{}.list(34489))
	if len(c.rows) != 1 || c.rows[0].target.url != ep34489 || !slices.Equal(picks, []int{1}) || c.warning == "" {
		t.Fatal("a failed season lookup must keep the exact episode with a visible warning")
	}
}

// 正片列表不能混入无关花絮，明确输入的特别篇则要保留对应标题等信息。
func TestBiliSpecialEpisodeDetails(t *testing.T) {
	var s biliSeason
	data := `{"result":{"episodes":[{"id":23,"title":"1"}],"section":[
		{"episodes":[{"id":4,"title":"预告"}]},
		{"episodes":[{"id":82,"title":"幕后SP","long_title":"花絮","duration":1156739},{"id":85,"title":"彩蛋"}]}
	]}}`
	if err := json.Unmarshal([]byte(data), &s); err != nil {
		t.Fatal(err)
	}
	if rows := s.list(0).rows; len(rows) != 1 || rows[0].item.Title != "1" {
		t.Fatal("season unexpectedly included unrelated extras")
	}
	c, selected := episodeChoices(t, s.list(82))
	if len(c.rows) != 2 || !slices.Equal(selected, []int{2}) || c.rows[1].item.Title != "幕后SP 花絮" ||
		c.rows[1].item.Duration != "19:16" || c.rows[1].target.url != "https://www.bilibili.com/bangumi/play/ep82" {
		t.Fatal("missing metadata for the linked special")
	}
}

// 用第 1001 集触发列表截断。即使前面已经填满整季，仍要为指定集保留位置并发出提示。
func TestBiliSeasonLimit(t *testing.T) {
	var s biliSeason
	for id := int64(1); id <= 1001; id++ {
		s.Result.Episodes = append(s.Result.Episodes, biliEpisode{ID: id})
	}
	for _, groups := range [][]inspection{{s.list(1001)}, {s.list(0), s.list(1001)}} {
		c, picks := episodeChoices(t, groups...)
		if len(c.rows) != 1000 || c.warning != limitWarning || !slices.Equal(picks, []int{1000}) ||
			c.rows[999].target.url != "https://www.bilibili.com/bangumi/play/ep1001" {
			t.Fatalf("the requested episode was dropped at the limit: groups=%d rows=%d picks=%v", len(groups), len(c.rows), picks)
		}
	}
}

// 构造固定的模拟播放响应，让分辨率、登录状态和临时地址的测试不受站点变化影响。
func sampleBili(t *testing.T) biliResult {
	t.Helper()
	var r biliResult
	err := json.Unmarshal([]byte(`{"access":"login","title":"第一话","info":{"timelength":1449822,"quality":32,
 "accept_quality":[120,112,80,64,32],
 "dash":{"video":[
 {"id":80,"width":1920,"height":1080,"size":88000000,"codecs":"avc1.4d","codecid":7,"bandwidth":1100000,"base_url":"https://a.bilivideo.com/v.m4s?test=shortlived"},
 {"id":112,"width":1920,"height":1080,"size":98000000,"codecs":"avc1.6d","codecid":7,"bandwidth":2100000,"base_url":"https://a.bilivideo.com/plus.m4s?test=shortlived"},
 {"id":32,"width":852,"height":480,"size":38000000,"codecs":"av01","codecid":13,"bandwidth":350000,"base_url":"https://a.bilivideo.com/480.m4s"},
 {"id":64,"width":1280,"height":720,"size":56000000,"codecs":"hev1","codecid":12,"bandwidth":900000,"base_url":"https://a.bilivideo.com/720.m4s"}],
 "audio":[
 {"id":30280,"codecs":"mp4a.40.2","size":18000000,"bandwidth":192000,"base_url":"https://a.bilivideo.com/a.m4s"},
 {"id":30216,"codecs":"mp4a.40.2","size":9000000,"bandwidth":64000,"base_url":"https://a.bilivideo.com/b.m4s"}]}}}`), &r)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// 在单次测试的上下文中替换播放查询，不修改全局实现，便于模拟账号变化。
func usingBili(ctx context.Context, play biliPlay) context.Context {
	return context.WithValue(ctx, biliSessionKey{}, play)
}

// 从目录解析一路核对到下载时重新获取地址。画质选择可以保存，临时媒体地址不得随任务持久化。
func TestBiliResolutionAndRenewal(t *testing.T) {
	calls := 0
	ctx := usingBili(t.Context(), func(ctx context.Context, q biliQuery) biliResult {
		calls++
		if q.Ep != 34489 || q.Download != (calls > 1) {
			t.Fatal("wrong playback query")
		}
		return sampleBili(t)
	})
	target := videoTarget{url: ep34489}
	inspection := inspect(ctx, locations{}, target, false, "best")
	if len(inspection.rows) != 1 {
		t.Fatal("not resolved")
	}
	row := inspection.rows[0]
	item := row.item
	if item.Status != "resolved" || item.Height != 1080 || item.Preferred != 1 || len(item.Options) != 3 ||
		item.Options[0].Size != 116000000 || item.Options[1].Height != 720 || item.BiliAccess != "login" {
		t.Fatal("bad authorized formats", item)
	}
	encoded, _ := json.Marshal(item)
	if strings.Contains(string(encoded), "shortlived") || strings.Contains(string(encoded), "bilivideo") {
		t.Fatal("short-lived URL in UI")
	}
	c := videoCatalog{id: "one", rows: []candidate{row}}
	batch, ok := c.selection(request{ID: "one", Selected: []int{1}, Formats: map[int]int{1: 1}})
	if !ok {
		t.Fatal("selection")
	}
	saved, _ := json.Marshal(batch)
	if strings.Contains(string(saved), "shortlived") || strings.Contains(string(saved), "bilivideo") || strings.Contains(string(saved), "login") {
		t.Fatal("private data in checkpoint")
	}
	args, body, message := biliDownload(ctx, locations{}, batch, 0)
	if message != "" || calls != 2 || !strings.Contains(string(body), "/plus.m4s") || !strings.Contains(string(body), "/a.m4s") ||
		strings.Contains(string(body), "/v.m4s") || strings.Contains(strings.Join(args, " "), "bilivideo") ||
		!strings.Contains(strings.Join(args, " "), "--load-info-json -") {
		t.Fatal("did not refresh or select the best real tracks", message)
	}
	batch.FormatIDs = nil
	batch.Quality = "720"
	_, body, message = biliDownload(ctx, locations{}, batch, 0)
	if message != "" || !strings.Contains(string(body), "/720.m4s") {
		t.Fatal("unresolved download ignored cap")
	}
	batch.Quality = "best"
	_, body, message = biliDownload(ctx, locations{}, batch, 0)
	if message != "" || !strings.Contains(string(body), "/plus.m4s") {
		t.Fatal("best not selected")
	}
	batch.FormatIDs = []string{"b120-12+a30280"}
	_, body, message = biliDownload(ctx, locations{}, batch, 0)
	if message == "" || len(body) > 0 {
		t.Fatal("silently downgraded selected quality")
	}
}

// 在解析标识、批次选择和下载启动三个环节分别检查试看限制，覆盖未提前解析的情况。
func TestBiliPreviewNeverDownloads(t *testing.T) {
	for _, result := range []biliResult{{Preview: true, Access: "login"}, {Info: biliInfo{Preview: 1}, Access: "guest"},
		{Access: "guest", Info: biliInfo{Duration: 1449661, Durl: []biliDirect{{Length: 360193, URL: "https://a.bilivideo.com/clip.mp4"}}}}} {
		ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return result })
		target := videoTarget{url: ep34489}
		answer := inspect(ctx, locations{}, target, false, "best")
		if len(answer.rows) != 1 || answer.rows[0].item.Status != "preview" || !strings.Contains(answer.rows[0].item.Message, "仅可试看") {
			t.Fatal("not labeled as preview")
		}
		c := videoCatalog{id: "one", rows: answer.rows}
		if _, ok := c.selection(request{ID: "one", Selected: []int{1}}); ok {
			t.Fatal("preview selectable")
		}
		var v view
		if err := attempt(ctx, locations{}, newTask([]string{ep34489}), 0, &v, func(view) {}); err == nil || !strings.Contains(v.Message, "仅可试看") {
			t.Fatal("preview not stopped before downloader launch")
		}
	}
}

// 接口异常、受保护内容、伪造域名和缺少音轨都要终止当前项，不能自动改用游客下载。
func TestBiliNoGuestFallbackOrUntrustedStreams(t *testing.T) {
	for _, mode := range []string{"error", "protected", "invalid-url", "missing-audio", "bad-response"} {
		result := sampleBili(t)
		switch mode {
		case "error":
			result.Access = "error"
		case "protected":
			result.Protected = true
		case "invalid-url":
			for i := range result.Info.Dash.Video {
				result.Info.Dash.Video[i].URL = "https://bilivideo.com.bad.test/item"
			}
		case "missing-audio":
			result.Info.Dash.Audio = nil
		case "bad-response":
			result.Access = ""
		}
		ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return result })
		_, body, msg := biliDownload(ctx, locations{}, newTask([]string{ep34489}), 0)
		if len(body) != 0 || msg == "" {
			t.Fatal("unsafe download", mode)
		}
	}
}

// 播放接口未识别账号时，提示会话不一致，并在启动下载器前拦截。
func TestBiliMismatchedSession(t *testing.T) {
	for _, preview := range []bool{false, true} {
		ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult {
			return biliResult{Access: "mismatch", Preview: preview}
		})
		plan := biliResolve(ctx, videoTarget{url: ep34489}, "best", false)
		if (plan.item.Status == "preview") != preview || !strings.Contains(plan.item.Message, "登录") {
			t.Fatal("missing session warning", plan.item.Message)
		}
		_, body, reason := biliDownload(ctx, locations{}, newTask([]string{ep34489}), 0)
		if body != nil || !strings.Contains(reason, "登录") {
			t.Fatal("invalid playback state allowed")
		}
	}
}

// 同一组轨道应按不同偏好选出对应画质，切换账号后不能继续沿用旧访问状态。
func TestBiliPlayChoices(t *testing.T) {
	r := sampleBili(t)
	track := r.Info.Dash.Video[0]
	track.ID, track.Height, track.Width, track.Codecid = 120, 2160, 3840, 12
	track.URL = "https://example.bilivideo.com/4k.m4s"
	r.Info.Dash.Video = append(r.Info.Dash.Video, track)
	ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return r })
	for q, h := range map[string]int{"best": 2160, "720": 720, "1080": 1080} {
		plan := biliResolve(ctx, videoTarget{url: ep34489}, q, false)
		if len(plan.item.Options) != 4 || plan.item.Height != h {
			t.Fatalf("preference %s, height %d", q, plan.item.Height)
		}
	}
	r.Preview = true
	_, body, reason := biliDownload(ctx, locations{}, newTask([]string{ep34489}), 0)
	if len(body) > 0 || !strings.Contains(reason, "仅可试看") {
		t.Fatal("stale access after account change")
	}
}

// 既有权限和选轨用例只需要检查第一条命令。
func biliDownload(ctx context.Context, p locations, t task, i int) ([]string, []byte, string) {
	routes, msg := biliDownloads(ctx, p, t, i)
	if len(routes) == 0 {
		return nil, nil, msg
	}
	return routes[0].args, routes[0].payload, msg
}

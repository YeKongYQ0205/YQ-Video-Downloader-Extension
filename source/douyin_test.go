package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const dyOne = "7719846097094479154"
const dyPage = "https://www.douyin.com/video/" + dyOne
const dyTwo = "7719846097094479155"
const dyFile = "https://v11-weba.douyinvod.com/sample/path/clip.mp4?test=ephemeral"

type dyTestHTTP func(*http.Request) (*http.Response, error)

func (fn dyTestHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// 验证插入浏览器检索链路时不会把长 ID 转成浮点数，或把非作品网页当作可执行的请求。
func TestDouyinTargets(t *testing.T) {
	for _, raw := range []string{dyPage, dyPage + "?foo=1", "https://douyin.com/video/" + dyOne + "/",
		"https://www.douyin.com/?modal_id=" + dyOne,
		"https://www.douyin.com/user/example?modal_id=" + dyOne,
		"https://www.iesdouyin.com/share/video/" + dyOne + "/?from=share",
		"https://www.douyin.com/jingxuan?modal_id=" + dyOne} {
		kind, id := douyinTarget(raw)
		if kind != "video" || id != dyOne {
			t.Errorf("%s gave %s %s", raw, kind, id)
		}
	}
	for _, raw := range []string{"https://www.douyin.com/note/" + dyOne, "https://www.douyin.com/user/abc",
		"https://live.douyin.com/1234", "https://www.douyin.com/video/0", "https://www.douyin.com/?modal_id=1e10",
		"https://www.douyin.com/video/111?modal_id=222", "https://v.douyin.com/abc/extra"} {
		if k, _ := douyinTarget(raw); k != "unsupported" {
			t.Errorf("wrongly routed %s", raw)
		}
	}
	for _, raw := range []string{"https://www.douyin.com.invalid/video/1", "https://douyinvod.com/a.mp4", "https://notdouyin.com/video/123"} {
		if k, _ := douyinTarget(raw); k != "" {
			t.Errorf("unexpected site %s", raw)
		}
	}
	if kind, id := douyinTarget("https://v.douyin.com/Ab_c-123/?from=copy"); kind != "short" || id != "Ab_c-123" {
		t.Fatal("lost short code")
	}
}

// 短链仅允许在指定站点跳转，拿到作品号就结束，绝不能把用户粘贴的查询参数转发出去。
func TestDouyinShareRedirect(t *testing.T) {
	for _, tc := range []struct {
		location string
		expect   bool
	}{
		{"https://www.iesdouyin.com/share/video/" + dyOne + "/?from=app", true},
		{dyPage, true}, {"http://www.douyin.com/video/" + dyOne, false},
		{"https://www.douyin.com.invalid/video/" + dyOne, false}, {"https://untrusted.invalid/track", false},
		{"https://www.douyin.com:8888/video/" + dyOne, false}, {"https://v.douyin.com/start/", false},
		{"https://www.iesdouyin.com/share/note/" + dyOne + "/", false},
	} {
		calls := 0
		rt := dyTestHTTP(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://v.douyin.com/start/" || r.Header.Get("Cookie") != "" {
				t.Fatal("unsafe request")
			}
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {tc.location}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		id := douyinExpand(t.Context(), "start", rt)
		if (id == dyOne) != tc.expect || calls != 1 {
			t.Errorf("wrong redirect decision for %q calls=%d", tc.location, calls)
		}
	}
}

func dySession(ctx context.Context, fn douyinPlay) context.Context {
	return context.WithValue(ctx, douyinSessionKey{}, fn)
}
func dySample() douyinResult {
	return douyinResult{ID: dyOne, State: "ok", Title: "一个标题", Duration: 160299, Cover: "https://p3.douyinpic.com/cover.jpeg", Tracks: []douyinTrack{
		{Width: 720, Height: 1280, Codec: "h264", Size: 25000000, FileID: "small", URLs: []string{dyFile}},
		{Width: 1080, Height: 1920, Codec: "h265", Size: 48000000, FileID: "largeH", URLs: []string{dyFile}},
		{Width: 1080, Height: 1920, Codec: "h264", Size: 35000000, FileID: "large", URLs: []string{dyFile}},
	}}
}

// 一次检索中长链和弹窗页应合并，点击卡片后始终由同一作品号重新取址。
func TestDouyinSelectionAndRenewal(t *testing.T) {
	calls := 0
	ctx := dySession(t.Context(), func(_ context.Context, q douyinQuery) douyinResult {
		calls++
		if q.ID != dyOne || q.Download != (calls >= 4) {
			t.Errorf("unexpected query %#v", q)
		}
		r := dySample()
		for i := range r.Tracks {
			if !q.Download {
				r.Tracks[i].URLs = nil
			} else {
				r.Tracks[i].URLs = []string{dyFile + "-fresh"}
			}
		}
		return r
	})
	a := inspect(ctx, locations{}, videoTarget{url: dyPage + "?from=share"}, true, "best")
	b := inspect(ctx, locations{}, videoTarget{url: "https://www.douyin.com/?modal_id=" + dyOne}, true, "best")
	c := videoCatalog{id: "test", groups: []inspection{a, b}}
	c.combine()
	if len(c.rows) != 1 || c.rows[0].target.url != dyPage || c.rows[0].item.Title != "一个标题" {
		t.Fatalf("wrong catalog: %d, %s", len(c.rows), c.warning)
	}
	p := inspect(ctx, locations{}, c.rows[0].target, false, "720")
	if len(p.rows) != 1 {
		t.Fatal(p.warning)
	}
	row := p.rows[0].item
	if row.Status != "resolved" || len(row.Options) != 2 || row.Preferred != 2 || row.Options[1].Edge != 720 || row.Options[0].Size != 35000000 || row.Duration != "02:40" {
		t.Fatalf("wrong portrait formats: %+v", row)
	}
	c.rows[0] = p.rows[0]
	task, ok := c.selection(request{ID: "test", Selected: []int{1}, Formats: map[int]int{1: 2}})
	if !ok {
		t.Fatal("cannot select")
	}
	task.Quality = "best"
	data, _ := json.Marshal([]any{task, row})
	if strings.Contains(string(data), "ephemeral") || strings.Contains(string(data), "from=share") {
		t.Fatal("media or sharing parameters persisted")
	}
	plan, msg := douyinPrepare(ctx, task, 0)
	if msg != "" || calls != 4 || plan.track.Width != 720 || plan.track.URLs[0] != dyFile+"-fresh" {
		t.Fatalf("selected stream not renewed: %q", msg)
	}
	task.FormatIDs[0] = "unavailable"
	if _, msg := douyinPrepare(ctx, task, 0); msg == "" {
		t.Fatal("silently switched formats")
	}
}

// 拒绝 ID 漂移、无权限页面、未知来源、缺音轨的分轨视频和不合规的地址。
func TestDouyinRejectsUnsafeResults(t *testing.T) {
	for _, state := range []string{"protected", "preview", "permission", "unavailable", "verify", "wrong", "error", ""} {
		ctx := dySession(t.Context(), func(context.Context, douyinQuery) douyinResult { r := dySample(); r.State = state; return r })
		if _, msg := douyinPrepare(ctx, newTask([]string{dyPage}), 0); msg == "" {
			t.Error("accepted state", state)
		}
	}
	for _, change := range []func(*douyinResult){
		func(r *douyinResult) { r.ID = dyTwo },
		func(r *douyinResult) { r.Tracks = nil },
		func(r *douyinResult) { r.Tracks[0].Split = true },
		func(r *douyinResult) { r.Tracks[0].URLs = nil },
		func(r *douyinResult) { r.Tracks[0].URLs = []string{"https://v.douyinvod.com.evil.invalid/a"} },
		func(r *douyinResult) { r.Tracks[0].URLs = []string{"http://v.douyinvod.com/a"} },
		func(r *douyinResult) { r.Tracks[0].URLs = []string{"https://user@v.douyinvod.com/a"} },
		func(r *douyinResult) { r.Tracks[0].URLs = []string{"https://v.douyinvod.com:999/a"} },
		func(r *douyinResult) { r.Tracks[0].URLs = []string{"https://127.0.0.1/a"} },
		func(r *douyinResult) { r.Tracks[0].Width = -1 },
	} {
		ctx := dySession(t.Context(), func(context.Context, douyinQuery) douyinResult {
			r := dySample()
			r.Tracks = r.Tracks[:1]
			change(&r)
			return r
		})
		if _, msg := douyinPrepare(ctx, newTask([]string{dyPage}), 0); msg == "" {
			t.Error("accepted bad input")
		}
	}
}

func TestDouyinBridgeAndCancel(t *testing.T) {
	b := newBrowserBridge()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan douyinResult, 1)
	go func() { done <- b.douyin(ctx, douyinQuery{ID: dyOne}) }()
	q := <-b.requests
	if q.Status != "douyin" || q.Douyin.ID != dyOne {
		t.Fatal("incorrect browser message")
	}
	b.receive(request{ID: q.ID, Bili: &biliResult{Access: "login"}})
	b.receive(request{ID: q.ID, Douyin: &douyinResult{ID: dyOne, State: "ok"}})
	if r := <-done; r.ID != dyOne {
		t.Fatal("wrong reply type")
	}
	go func() { done <- b.douyin(ctx, douyinQuery{ID: dyTwo}) }()
	<-b.requests
	cancel()
	if r := <-done; r.State == "ok" {
		t.Fatal("cancelled query succeeded")
	}
}

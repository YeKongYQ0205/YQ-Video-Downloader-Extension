package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// 模拟用户选中第二 P 后，投稿者交换分 P 顺序、撤下该 P 或将投稿改为跳转。
// 解析、直接下载、重启和重试都要找回同一 CID，不能按当前位置下载另一个视频。
func TestBiliPartIdentity(t *testing.T) {
	before := http.DefaultTransport
	defer func() { http.DefaultTransport = before }()
	const bv = "BV1GJ411x7h7"
	const url = "https://www.bilibili.com/video/" + bv
	pages := `"pages":[{"page":1,"cid":101,"part":"甲"},{"page":2,"cid":202,"part":"乙"}]`
	http.DefaultTransport = dyTestHTTP(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/x/web-interface/view" || r.URL.Query().Get("bvid") != bv {
			t.Fatal("unexpected metadata request")
		}
		body := `{"code":0,"data":{"bvid":"` + bv + `","title":"投稿",` + pages + `}}`
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var calls []int64
	ctx := usingBili(t.Context(), func(_ context.Context, q biliQuery) biliResult {
		calls = append(calls, q.CID)
		if q.CID != 202 || q.BVID != bv {
			t.Errorf("unexpected playback target: %s %d", q.BVID, q.CID)
		}
		sample := sampleBili(t)
		sample.Title = ""
		return sample
	})
	list := inspect(ctx, locations{}, videoTarget{url: url}, true, "best")
	if len(list.rows) != 2 {
		t.Fatal("unexpected parts", list.warning)
	}
	c := videoCatalog{id: "batch", groups: []inspection{list}}
	c.combine()
	b, ok := c.selection(request{ID: c.id, Selected: []int{2}})
	if !ok {
		t.Fatal("selection failed")
	}
	p, _ := parallelFixture(t)
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.save(b); err != nil {
		t.Fatal(err)
	}
	b, err := p.load()
	if err != nil {
		t.Fatal(err)
	}
	pages = `"pages":[{"page":1,"cid":202,"part":"乙"},{"page":2,"cid":101,"part":"甲"}]`
	row := biliResolve(ctx, c.rows[1].target, "best", false).item
	if !strings.Contains(row.Title, "乙") || row.Status != "resolved" {
		t.Error("resolution lost original part", row.Title)
	}
	_, data, msg := biliDownload(ctx, p, b, 0)
	var info struct{ ID, Title string }
	if msg != "" || json.Unmarshal(data, &info) != nil || info.ID != bv+"-cid202" || info.Title != "投稿 P1 乙" || len(calls) != 2 {
		t.Error("direct download lost original part", msg)
	}
	for _, changed := range []string{
		`"pages":[{"page":2,"cid":101,"part":"甲"}]`,
		`"redirect_url":"https://www.bilibili.com/bangumi/play/ep34489"`,
	} {
		pages = changed
		_, payload, msg := biliDownload(ctx, p, b, 0)
		if msg == "" || len(payload) != 0 || len(calls) != 2 {
			t.Error("unexpected fallback for removed part")
		}
	}
}

// 缺少标识的旧记录仍可恢复。错位的、新增在非 BV 条目上的标识不得参与恢复。
func TestBiliSavedIdentityValidation(t *testing.T) {
	b := newTask([]string{"https://example.test/1.mp4", "https://www.bilibili.com/video/BV1GJ411x7h7?p=2"})
	b.Selection = []int{0, 0}
	b.Expanded = true
	data, _ := json.Marshal(b)
	for _, tc := range []struct {
		ids string
		ok  bool
	}{
		{"", true}, {"[0,202]", true}, {"[1,202]", false}, {"[0]", false}, {"[0,-2]", false}, {"[0,9007199254740992]", false},
	} {
		raw := string(data)
		if tc.ids != "" {
			raw = raw[:len(raw)-1] + `,"cids":` + tc.ids + "}"
		}
		var got task
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if got.validSelection() != tc.ok {
			t.Errorf("unexpected validation for cids %s", tc.ids)
		}
	}
}

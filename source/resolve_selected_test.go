package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 20 个分 P 中只选择第 2、19 个，解析轮次只共享投稿详情，不能缓存账号播放信息。
func TestResolveOnlySelectedParts(t *testing.T) {
	before := http.DefaultTransport
	defer func() { http.DefaultTransport = before }()
	const bv = "BV1GJ411x7h7"
	parts := make([]string, 20)
	for i := range parts {
		parts[i] = fmt.Sprintf(`{"page":%d,"cid":%d,"part":"第%d段"}`, i+1, 101+i, i+1)
	}
	var details, play atomic.Int32
	http.DefaultTransport = dyTestHTTP(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/x/web-interface/view" || r.URL.Query().Get("bvid") != bv {
			t.Errorf("unexpected request")
			return nil, io.ErrUnexpectedEOF
		}
		details.Add(1)
		body := `{"code":0,"data":{"bvid":"` + bv + `","title":"分段测试","pages":[` + strings.Join(parts, ",") + `]}}`
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	sample := sampleBili(t)
	ctx = usingBili(ctx, func(_ context.Context, q biliQuery) biliResult {
		play.Add(1)
		if q.CID != 102 && q.CID != 119 {
			t.Errorf("unselected CID %d", q.CID)
		}
		return sample
	})
	list := inspect(ctx, locations{}, videoTarget{url: biliHome + "video/" + bv}, true, "best")
	if len(list.rows) != 20 {
		t.Fatal("fixture")
	}
	c := videoCatalog{id: "pick", phase: "results", groups: []inspection{list}}
	c.combine()
	defer c.close()
	c.rows[4].item.Status = "resolved"
	c.rows[4].item.Options = []formatOption{{selector: "unchanged", Height: 480}}
	c.rows[4].item.Size = 12345
	details.Store(0)
	for n := 1; n <= 2; n++ {
		var first view
		if !c.handle(ctx, locations{}, request{Action: "resolve", ID: c.id, Concurrency: 6, Quality: "best", Selected: []int{19, 2}}, func(v view) { first = v }, func(s string) { t.Fatal(s) }) {
			t.Fatal("resolve not handled")
		}
		if first.Total != 2 {
			t.Errorf("wrong scope, expected 2, got %d", first.Total)
		}
		var got []int
		for c.phase == "resolving" {
			select {
			case e := <-c.updates:
				c.receive(e, func(v view) { got = append(got, v.Items[0].Link) })
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, []int{2, 19}) || int(details.Load()) != n || int(play.Load()) != 2*n {
			t.Fatalf("rows=%v, calls for details=%d playback=%d", got, details.Load(), play.Load())
		}
		if old := c.rows[4].item; old.Status != "resolved" || old.Size != 12345 || len(old.Options) != 1 || old.Options[0].Height != 480 {
			t.Fatal("unselected result overwritten")
		}
	}
	if _, _, msg := biliDownload(ctx, locations{}, newTask([]string{biliHome + "video/" + bv + "?p=2"}), 0); msg != "" || details.Load() != 3 || play.Load() != 5 {
		t.Fatal("download skipped independent check", msg)
	}
}

func TestInvalidResolveSelection(t *testing.T) {
	for _, raw := range []string{"[]", "[0]", "[1,1]", "[2]", "[-1]"} {
		c := videoCatalog{id: "pick", phase: "results", rows: []candidate{{target: videoTarget{url: "https://example.test/one.mp4"}, item: itemView{Status: "resolved", Size: 42}}}}
		var req request
		if err := json.Unmarshal([]byte(`{"action":"resolve","id":"pick","selected":`+raw+`}`), &req); err != nil {
			t.Fatal(err)
		}
		var notice string
		c.handle(t.Context(), locations{}, req, func(view) {}, func(s string) { notice = s })
		if notice == "" || c.phase != "results" || c.rows[0].item.Size != 42 {
			c.close()
			t.Fatal("bad selection changed catalog", raw)
		}
	}
}

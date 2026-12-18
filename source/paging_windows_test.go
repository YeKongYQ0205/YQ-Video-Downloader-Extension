package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 活动项在每页都可操作，未启动、暂停和失败项各自只出现一次。长封面经 JSON 转义后仍应小于单帧上限。
func TestAllQueuePagesBounded(t *testing.T) {
	active := map[int]view{}
	var waiting []view
	var pending []int
	for i := range maxExpandedLinks {
		row := view{Link: i + 1, Title: strings.Repeat("测", 120), Thumbnail: strings.Repeat("&", 2048)}
		switch {
		case i < maxConcurrency:
			row.Status = "downloading"
			active[i] = row
		case i == maxExpandedLinks-1:
			row.Status = "failed"
			row.Message = "磁盘空间不足。"
			waiting = append(waiting, row)
		case i%17 == 0:
			pending = append(pending, i)
		default:
			row.Status = "paused"
			waiting = append(waiting, row)
		}
	}
	s := snapshot(view{Links: maxExpandedLinks}, active, waiting, pending...)
	seen := map[int]bool{}
	for n := 1; n <= s.Pages; n++ {
		v := s.forPage(n)
		raw, err := json.Marshal(v)
		if err != nil || len(raw) >= 1024*1024 || v.Failed != 1 || v.Paused+v.Failed+len(pending) != v.Waiting || v.Page != n || len(v.Items) > maxWaitingItems+maxConcurrency {
			t.Fatal("invalid frame", n, len(raw), v.Waiting, v.Failed, v.Paused)
		}
		for i, item := range v.Items {
			if i < maxConcurrency {
				if item.Link != i+1 || item.Status != "downloading" {
					t.Fatal("missing active row")
				}
				continue
			}
			if seen[item.Link] {
				t.Fatal("duplicate", item.Link)
			}
			seen[item.Link] = true
		}
	}
	if len(seen) != maxExpandedLinks-maxConcurrency || !seen[maxExpandedLinks] || s.Page != 1 {
		t.Fatal("missing row or mutated snapshot")
	}
}

// 已生成的页可直接发送。即使整批都暂停，构造快照时也不能每项单独分配一份堆对象。
func TestQueuePageAllocation(t *testing.T) {
	waiting := make([]view, maxExpandedLinks)
	for i := range waiting {
		waiting[i] = view{Link: i + 1, Status: "paused"}
	}
	var v view
	if n := testing.AllocsPerRun(10, func() { v = snapshot(view{}, nil, waiting) }); n >= maxWaitingItems {
		t.Errorf("1000 paused items caused %.0f allocations per snapshot", n)
	}
	if n := testing.AllocsPerRun(10, func() { v = v.forPage(1) }); n != 0 {
		t.Errorf("sending the current page required %.0f new allocations", n)
	}
	last := v.forPage(20)
	if len(last.Items) != 50 || last.Items[49].Link != 1000 || v.Items[0].Link != 1 {
		t.Fatal("page bounds or snapshot changed")
	}
}

// 纯进度可共享等待区。恢复、暂停或移除另一页的项目必须更新队列，并保留旧帧。
func TestQueueProgressAcrossControls(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask(make([]string, 53))
	b.Expanded, b.Concurrency = true, 5
	b.Selection, b.Paused = make([]int, 53), make([]bool, 53)
	for i := range b.URLs {
		b.URLs[i], b.Paused[i] = fmt.Sprintf("https://example.test/%d.mp4", i+1), i > 0
	}
	b.controls = make(chan itemControl, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	events := make(chan event, 8)
	go runDownloads(ctx, p, b, events, func(ctx context.Context, _ locations, _ task, _ int, v *view, report func(view)) error {
		v.Status, v.Bytes = "downloading", 1
		report(*v)
		v.Bytes++
		report(*v)
		<-ctx.Done()
		return ctx.Err()
	})
	next := func() view {
		t.Helper()
		select {
		case ev := <-events:
			if ev.end != nil {
				t.Fatal("early exit", ev.state.Message)
			}
			return ev.state.forPage(2)
		case <-ctx.Done():
			t.Fatal("queue did not react to control")
			return view{}
		}
	}
	next() // preparing
	first, progress := next(), next()
	if first.Items[0].Bytes != 1 || progress.Items[0].Bytes != 2 || first.Paused != 52 {
		t.Fatal("lost progress or changed previous frame")
	}
	b.controls <- itemControl{Link: 53}
	resumed := next()
	if resumed.Paused != 51 || resumed.Items[1].Link != 53 || resumed.Items[1].Status != "preparing" {
		t.Fatal("did not use spare slot for resumed item")
	}
	next()
	next()
	b.controls <- itemControl{Link: 53, Pause: true}
	if next().Items[1].Status != "pausing" || next().Paused != 52 {
		t.Fatal("pause lost")
	}
	b.controls <- itemControl{Link: 52, Remove: true}
	after := next()
	if after.Removed != 1 || after.Waiting != 51 || len(after.Items) != 2 ||
		after.Items[1].Link != 53 || after.Items[1].Bytes != 2 || first.Items[1].Link != 52 ||
		first.Items[2].Status != "paused" || first.Items[2].Bytes != 0 {
		t.Fatal("wrong page after remove or old page overwritten")
	}
	cancel()
	if (<-events).end == nil {
		t.Fatal("expected terminal event")
	}
}

// 在停下来的真实本地会话中翻页、操作第 51 和第 1000 项。测试只在临时目录中运行。
func TestQueuePageControls(t *testing.T) {
	if os.Getenv("VB_BIN") == "" {
		t.Skip("set VB_BIN for queue actions")
	}
	t.Setenv("NO_PROXY", "*")
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	var requested, wrong atomic.Int32
	clip := string(fixtureMP4(t, 8192, "blue"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1000.mp4" {
			wrong.Add(1)
		} else {
			requested.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "video.mp4", time.Time{}, strings.NewReader(clip))
	}))
	defer server.Close()
	base := t.TempDir()
	id := strings.Repeat("f", 32)
	p := locations{root: filepath.Join(base, "Downloads"), work: filepath.Join(base, "YQ", stateDirectory, "active-"+id)}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	urls := make([]string, maxExpandedLinks)
	for i := range urls {
		urls[i] = fmt.Sprintf("%s/%d.mp4", server.URL, i+1)
	}
	b := newTask(urls)
	b.Concurrency, b.Expanded, b.Selection = 1, true, make([]int, len(urls))
	if err := p.save(b); err != nil {
		t.Fatal(err)
	}
	c := launchProfileClient(t, ctx, base, id)
	defer c.close()
	v := c.receive(t)
	if v.Status != "paused" || v.Page != 1 || v.Pages != 20 || v.PageSize != 50 || v.Waiting != 1000 || v.Paused != 1000 || len(v.Items) != 50 || v.Items[0].Link != 1 {
		t.Fatal("invalid first page", v.Status, v.Page, v.Pages, v.Waiting)
	}
	page := func(n int) view {
		c.send(t, request{Action: "page", ID: b.ID, Page: n})
		v := c.receive(t)
		if len(v.Items) == 0 || n == 2 && v.Items[0].Link != 51 {
			t.Fatal("cannot reach row 51")
		}
		c.send(t, request{Action: "page", ID: "old", Page: 3})
		if c.receive(t).Items[0].Link != v.Items[0].Link {
			t.Fatal("stale page request mutated current page")
		}
		return v
	}
	if got := page(2); got.Items[0].Title != "51.mp4" {
		t.Fatal("row 51 missing title")
	}
	c.send(t, request{Action: "removeItem", ID: b.ID, Link: 51, Confirmed: true})
	v = c.receive(t)
	if v.Removed != 1 || v.Items[0].Link != 52 {
		t.Fatal("wrong item removed or page reset")
	}
	v = page(9999)
	if len(v.Items) != 49 || v.Items[48].Link != 1000 {
		t.Fatal("missing final row")
	}
	c.send(t, request{Action: "resumeItem", ID: b.ID, Link: 1000})
	v = untilState(t, c, "paused")
	if v.Completed != 1 || len(v.Items) != 48 || requested.Load() == 0 || wrong.Load() != 0 {
		t.Fatal("wrong item resumed or lost place", v.Completed, len(v.Items), requested.Load(), wrong.Load())
	}
	if v = page(-1); v.Items[0].Link != 1 {
		t.Fatal("cannot return to first page")
	}
}

// 用户在暂停期间移动了已保存文件，移除最后一个排队项时仍应重新核验，不能直接宣布成功。
func TestRecheckWhenRemovingLastPending(t *testing.T) {
	base := t.TempDir()
	id := strings.Repeat("e", 32)
	p := locations{root: filepath.Join(base, "Downloads"), work: filepath.Join(base, "YQ", stateDirectory, "active-"+id)}
	b := newTask([]string{"https://example.test/a.mp4", "https://example.test/b.mp4"})
	b.Expanded, b.Concurrency, b.Selection, b.Finished[0] = true, 1, []int{0, 0}, true
	if os.MkdirAll(p.work, 0700) != nil || os.MkdirAll(p.out(b), 0700) != nil || p.prepareParts(b.ID) != nil || fakeSave(p, b, 0) != nil || p.save(b) != nil {
		t.Fatal("setup")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := launchProfileClient(t, ctx, base, id)
	defer c.close()
	if got := c.waitFor(t, "paused"); got.Completed != 1 || len(got.Items) != 1 {
		t.Fatal("unexpected stopped batch")
	}
	if err := os.Rename(filepath.Join(p.out(b), "01 - sample.mp4"), filepath.Join(p.out(b), "other.mp4")); err != nil {
		t.Fatal(err)
	}
	c.send(t, request{Action: "removeItem", ID: b.ID, Confirmed: true, Link: 2})
	v := c.receive(t)
	if v.Status != "failed" || v.Completed != 0 || v.Failed != 1 || len(v.Items) != 1 || v.Items[0].Link != 1 {
		t.Fatal("missing file incorrectly treated as complete", v.Status, v.Completed)
	}
}

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 真实本地连接复现“第 1 项手动暂停、第 2 项 404、第 3 项成功”。重连必须仍能区分三种结果。
func TestRetryMixedQueueAfterReconnect(t *testing.T) {
	if os.Getenv("VB_BIN") == "" {
		t.Skip("set VB_BIN for local retry")
	}
	t.Setenv("NO_PROXY", "*")
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	var paused, failed, saved atomic.Int32
	var repaired atomic.Bool
	clip := fixtureMP4(t, 1<<20, "blue")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		switch r.URL.Path {
		case "/broken.mp4":
			failed.Add(1)
			if !repaired.Load() {
				w.WriteHeader(404)
				return
			}
		case "/paused.mp4":
			paused.Add(1)
			if !repaired.Load() {
				w.Header().Set("Content-Length", "1048576")
				if r.Method != "HEAD" {
					w.Write(clip[:256<<10])
					select {
					case <-r.Context().Done():
					case <-ctx.Done():
					}
				}
				return
			}
		default:
			saved.Add(1)
		}
		http.ServeContent(w, r, "movie.mp4", time.Time{}, strings.NewReader(string(clip)))
	}))
	defer server.Close()
	defer cancel()
	id := strings.Repeat("b", 32)
	c := launchProfileClient(t, ctx, base, id)
	defer c.close()
	c.waitFor(t, "idle")
	c.send(t, request{Action: "search", URLs: []string{server.URL + "/paused.mp4", server.URL + "/broken.mp4", server.URL + "/saved.mp4"}, Concurrency: 1})
	results := untilState(t, c, "results")
	c.send(t, request{Action: "startSelected", ID: results.ID, Selected: []int{1, 2, 3}, Concurrency: 1, Quality: "best"})
	v := c.waitFor(t, "downloading")
	c.send(t, request{Action: "pauseItem", Link: 1, ID: v.ID})
	check := func(v view) {
		t.Helper()
		if v.Status != "failed" || v.Completed != 1 || len(v.Items) != 2 || v.Items[0].Status != "paused" || v.Items[0].Message != "" || v.Items[1].Status != "failed" || v.Items[1].Message == "" {
			t.Errorf("wrong mixed result: %s (saved %d), rows=%+v", v.Status, v.Completed, v.Items)
		}
	}
	check(untilState(t, c, "failed"))
	c.close()
	c = launchProfileClient(t, ctx, base, id)
	defer c.close()
	v = c.receive(t)
	check(v)
	repaired.Store(true)
	paused.Store(0)
	failed.Store(0)
	saved.Store(0)
	c.send(t, request{Action: "resume", ID: v.ID})
	v = untilState(t, c, "paused", "done")
	if v.Status != "paused" || v.Completed != 2 || len(v.Items) != 1 || v.Items[0].Link != 1 || paused.Load() != 0 || failed.Load() == 0 || saved.Load() != 0 {
		t.Fatalf("retry did not isolate failure: %s counts %d/%d/%d", v.Status, paused.Load(), failed.Load(), saved.Load())
	}
	c.send(t, request{Action: "resumeAll", ID: v.ID})
	if v := untilState(t, c, "done"); v.Completed != 3 || paused.Load() == 0 {
		t.Fatal("explicit resume all failed")
	}
}

// 错误说明属于具体编号，不能被末帧覆盖。移除失败项后，它的原因不能留在下一次恢复里。
func TestDistinctFailures(t *testing.T) {
	p, b := parallelFixture(t)
	b.Paused = []bool{true, false, false, false}
	run := runBatchTest(t, p, b, func(ctx context.Context, p locations, b task, i int, v *view, _ func(view)) error {
		switch i {
		case 1:
			v.Message = "没有符合所选画质的视频格式。"
		case 2:
			v.Message = "磁盘空间不足，请腾出空间再继续。"
		default:
			return fakeSave(p, b, i)
		}
		return errors.New("unshown diagnostic")
	})
	if run.ok {
		t.Fatal("should fail")
	}
	next, err := p.load()
	if err != nil {
		t.Fatal(err)
	}
	v := p.batchView(next, "paused")
	next.showStopped(&v, nil)
	if len(v.Items) != 3 || v.Items[0].Status != "paused" || v.Items[1].Message != "没有符合所选画质的视频格式。" || v.Items[2].Message != "磁盘空间不足，请腾出空间再继续。" {
		t.Fatalf("lost failure details: %+v", v.Items)
	}
	if !next.remove(p, 1) {
		t.Fatal("remove failed")
	}
	next, err = p.load()
	if err != nil {
		t.Fatal(err)
	}
	next.showStopped(&v, nil)
	if len(v.Items) != 2 || v.Items[1].Link != 3 || v.Items[1].Status != "failed" || v.Items[1].Message != "磁盘空间不足，请腾出空间再继续。" {
		t.Fatal("wrong item after removal")
	}
}

func TestRetryDoesNotParseDisplayText(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/clip.mp4"})
	attempts := 0
	runBatchTest(t, p, b, func(_ context.Context, _ locations, _ task, _ int, v *view, _ func(view)) error {
		attempts++
		v.Message = "此链接需要在本地网络中授权。"
		return errors.New("access denied")
	})
	if attempts != 1 {
		t.Errorf("localized message triggered %d attempts", attempts)
	}
}

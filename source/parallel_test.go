package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 每个并发测试独占工作目录和任务，避免相同编号的临时文件在用例之间互相影响。
func parallelFixture(t *testing.T) (locations, task) {
	base := t.TempDir()
	p := locations{filepath.Join(base, "Downloads"), filepath.Join(base, "YQ", stateDirectory, "active"), base}
	b := newTask([]string{"https://test.example/1", "https://test.example/2", "https://test.example/3", "https://test.example/4"})
	b.Concurrency, b.Expanded = 2, true
	return p, b
}

// 检查实际传入下载工具的路径、分片并发和画质参数，兼顾旧版串行任务的续传位置。
func TestDownloadArgs(t *testing.T) {
	p, b := parallelFixture(t)
	for _, q := range []string{"", "best", "720", "1080"} {
		b.Quality = q
		for i := range b.URLs {
			args := downloadArgs(p, b, i)
			prefix := fmt.Sprintf("%02d", i+1)
			if !slices.Contains(args, "temp:"+filepath.Join(p.parts(b.ID), prefix)) ||
				!slices.Contains(args, p.archive(b.ID, i)) || !strings.HasPrefix(args[slices.Index(args, "-o")+1], prefix+" - ") ||
				args[slices.Index(args, "--concurrent-fragments")+1] != "3" {
				t.Fatal("paths or fragment limit", args)
			}
			if q == "720" || q == "1080" {
				if !slices.Contains(args, "bv*[height<=?"+q+"]+ba/b[height<=?"+q+"]") {
					t.Fatal("missing quality cap", args)
				}
			} else if slices.Contains(args, "-f") {
				t.Fatal("unexpected format override")
			}
		}
	}
	b.Concurrency = 0
	if parallelism(b) != 1 || !slices.Contains(downloadArgs(p, b, 0), "temp:"+p.parts(b.ID)) {
		t.Fatal("legacy partial file location or serial mode changed")
	}
}

// 用不同顺序完成和中断各项，检查进度快照不会被随后写入修改，恢复时只启动尚未完成的项。
func TestParallelCheckpoint(t *testing.T) {
	p, b := parallelFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	events := make(chan event)
	fetch := func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		v.Status, v.Speed = "downloading", int64(i+1)
		report(*v)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		if i == 2 {
			v.Message = "暂不支持此链接。"
			return errors.New("unsupported")
		}
		return fakeSave(p, b, i)
	}
	go runDownloads(ctx, p, b, events, fetch)
	var first []itemView
	previous := 0
	for {
		ev := <-events
		v := ev.state
		if v.Completed < previous || v.Links != 4 || len(v.Items) > 2 {
			t.Fatal("invalid progress", v)
		}
		previous = v.Completed
		if ev.end != nil {
			if ev.ok || v.Completed != 3 || v.Message == "" || len(v.Items) != 0 ||
				len(first) != 2 || first[0].Link != 1 || first[1].Link != 2 {
				t.Fatal("partial batch or mutable snapshot", v, first)
			}
			break
		}
		if first == nil && v.Speed == 3 {
			first = v.Items
			close(release)
		}
	}
	got, err := p.load()
	if err != nil || !slices.Equal(got.Finished, []bool{true, true, false, true}) || slices.Contains(b.Finished, true) {
		t.Fatal("checkpoint", got.Finished, err)
	}
	go runDownloads(ctx, p, got, events, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		if i != 2 {
			t.Errorf("repeated finished link %d", i)
		}
		return fakeSave(p, b, i)
	})
	for {
		ev := <-events
		if ev.end != nil {
			if !ev.ok || ev.state.Completed != 4 {
				t.Fatal("resume", ev.state)
			}
			break
		}
	}
}

// 取消后必须等待运行中的执行单元退出，等待期间不能再调度排队项，也不能提前报告清理完成。
func TestCancelWaitsForWorkers(t *testing.T) {
	p, b := parallelFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := make(chan event)
	exited := make(chan int, len(b.URLs))
	go runDownloads(ctx, p, b, events, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		v.Speed = 1
		report(*v)
		<-ctx.Done()
		for range 8 {
			report(*v)
		}
		exited <- i
		return ctx.Err()
	})
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.state.Speed == 2 {
				cancel()
			}
			if ev.end != nil {
				if ev.ok || len(exited) != 2 || slices.Contains(ev.end.Finished, true) {
					t.Fatal("premature end or additional inputs launched")
				}
				return
			}
		case <-deadline:
			t.Fatal("cancellation blocked")
		}
	}
}

// 在测试目录模拟一次成功落盘，供调度测试观察哪些条目真正完成。
func fakeSave(p locations, b task, i int) error {
	path := filepath.Join(p.out(b), fmt.Sprintf("%02d - sample.mp4", i+1))
	if err := os.WriteFile(path, []byte("video"), 0600); err != nil {
		return err
	}
	if err := p.recordOutput(b, i, path); err != nil {
		return err
	}
	return os.WriteFile(p.archive(b.ID, i), []byte("generic clip\n"), 0600)
}

// 暂停单项要及时让出并发名额，恢复时还要沿用该项已有的下载进度。
func TestPauseResumeOneInput(t *testing.T) {
	p, b := parallelFixture(t)
	controls := make(chan itemControl, 4)
	b.Concurrency, b.controls = 1, controls
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := make(chan event)
	releaseSecond := make(chan struct{})
	// 只给一个并发名额，让恢复项先等待补位的任务结束。
	// 名额再次空出时，它应排在两个尚未启动的输入之前。
	var starts []int
	go runDownloads(ctx, p, b, events, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		starts = append(starts, i)
		switch {
		case len(starts) == 1:
			v.Status, v.Title, v.Format, v.Thumbnail, v.Duration = "downloading", "视频", "720p", "https://test.example/1.jpg", "02:13"
			v.Bytes, v.Size, v.Speed = 30, 100, 7
			report(*v)
			<-ctx.Done()
			return ctx.Err()
		case i == 1:
			select {
			case <-releaseSecond:
			case <-ctx.Done():
				return ctx.Err()
			}
		case i == 0:
			if v.Bytes != 30 || v.Title != "视频" {
				t.Error("resumed worker lost progress")
			}
		}
		return fakeSave(p, b, i)
	})
	stage := 0
	for {
		ev := <-events
		if ev.end != nil {
			if !ev.ok || stage != 3 || ev.state.Completed != 4 || !slices.Equal(starts, []int{0, 1, 0, 2, 3}) || slices.Contains(ev.end.Paused, true) {
				t.Fatal("unexpected resume order", stage, starts, ev.state)
			}
			break
		}
		item := ev.state.Items[0]
		switch {
		case stage == 0 && item.Status == "downloading":
			controls <- itemControl{Link: 1, Pause: true}
			stage++
		case stage == 1 && item.Status == "paused":
			if item.Bytes != 30 || item.Speed != 0 || item.Title != "视频" || item.Format != "720p" || item.Thumbnail == "" || item.Duration != "02:13" || ev.state.Link != 2 {
				t.Fatal("paused snapshot", ev.state)
			}
			got, err := p.load()
			if err != nil || !got.Paused[0] || got.Finished[0] {
				t.Fatal("missing pause checkpoint", err)
			}
			controls <- itemControl{Link: 1}
			stage++
		case stage == 2 && item.Status == "queued":
			close(releaseSecond)
			stage++
		}
	}
}

// 最后一个活动项暂停后，整批应进入可恢复的暂停状态，且保留对应卡片。
func TestPauseLastInput(t *testing.T) {
	for _, success := range []bool{false, true} {
		p, b := parallelFixture(t)
		b = newTask(b.URLs[:1])
		controls := make(chan itemControl, 1)
		b.controls = controls
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		events := make(chan event)
		go runDownloads(ctx, p, b, events, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
			v.Title = "视频"
			if !success {
				return errors.New("retry")
			}
			v.Status = "merging"
			report(*v)
			<-ctx.Done()
			return fakeSave(p, b, i)
		})
		for {
			ev := <-events
			if ev.end != nil {
				cancel()
				if ev.ok != success || ev.end.Finished[0] != success || ev.end.Paused[0] == success {
					t.Fatal("unexpected result", ev)
				}
				if !success && (ev.state.Status != "paused" || len(ev.state.Items) != 1 || ev.state.Items[0].Title != "视频" || ev.state.Items[0].Status != "paused") {
					t.Fatal("paused card lost", ev.state)
				}
				break
			}
			if ev.state.Status == "retrying" || ev.state.Status == "merging" {
				controls <- itemControl{Link: 1, Pause: true}
			}
		}
	}
}

// 大批量暂停时也要限制状态快照的字节数，防止单帧超出本地通信上限。
func TestBoundPausedSnapshots(t *testing.T) {
	waiting := make([]view, maxExpandedLinks)
	for i := range waiting {
		waiting[i] = view{Link: i + 1, Status: "paused", Thumbnail: strings.Repeat("&", 2048), Title: strings.Repeat("测", 120)}
	}
	v := snapshot(view{}, nil, waiting)
	payload, err := json.Marshal(v)
	if err != nil || len(payload) > 1024*1024 || len(v.Items) != 50 {
		t.Fatal("oversized message", len(payload), err)
	}
}

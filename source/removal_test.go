package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// 在并发下载中删除一个未完成项，检查先停对应进程再清理它的临时文件，其他项可独立继续。
func TestRemoveIndependently(t *testing.T) {
	p, b := parallelFixture(t)
	b.Selection = []int{2, 3, 5, 7}
	b.FormatIDs = []string{"hd", "low", "hd", "full+audio"}
	b.Concurrency = 1
	controls := make(chan itemControl, 8)
	b.controls = controls
	events := make(chan event)
	running := make(chan int, 4)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	doNotRemove := filepath.Join(p.parts(b.ID), "04", "safe.part")
	remove := filepath.Join(p.parts(b.ID), "01", "owner.part")
	go runDownloads(ctx, p, b, events, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		running <- i
		if i == 0 {
			for _, n := range []string{doNotRemove, remove} {
				if err := os.MkdirAll(filepath.Dir(n), 0700); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(n, []byte("unmerged"), 0600); err != nil {
					t.Error(err)
				}
			}
			v.Status = "downloading"
			report(*v)
			<-ctx.Done()
			if _, err := os.Stat(remove); err != nil {
				t.Error("partial cleaned before worker stopped")
			}
			return ctx.Err()
		}
		if i != 3 || b.FormatIDs[i] != "full+audio" || b.Selection[i] != 7 {
			t.Error("wrong surviving task", i)
		}
		return fakeSave(p, b, i)
	})
	step := 0
	for ev := range events {
		if ev.end != nil {
			if !ev.ok || step != 4 || ev.state.Completed != 1 || ev.state.Removed != 3 || !slices.Equal(ev.state.Finished, []int{4}) {
				t.Fatal("invalid result", step, ev.state)
			}
			break
		}
		items := ev.state.Items
		switch {
		case step == 0 && len(items) == 4 && items[0].Status == "downloading" && items[1].Status == "queued":
			controls <- itemControl{Link: 2, Pause: true}
			step++
		case step == 1 && items[1].Status == "paused":
			controls <- itemControl{Link: 2, Remove: true}
			step++
		case step == 2 && ev.state.Removed == 1:
			controls <- itemControl{Link: 3, Remove: true}
			step++
		case step == 3 && ev.state.Removed == 2:
			controls <- itemControl{Link: 1, Remove: true}
			step++
		}
	}
	if len(running) != 2 || <-running != 0 || <-running != 3 {
		t.Fatal("unexpected workers")
	}
	if _, err := os.Stat(remove); !os.IsNotExist(err) {
		t.Fatal("removed input still has private parts", err)
	}
	if _, err := os.Stat(doNotRemove); err != nil {
		t.Fatal("unrelated partial lost", err)
	}
	recovered, err := p.load()
	if err != nil || !slices.Equal(recovered.Removed, []bool{true, true, true, false}) || !slices.Equal(recovered.FormatIDs, b.FormatIDs) || !slices.Equal(recovered.Selection, b.Selection) {
		t.Fatal("incorrect checkpoint", err, recovered)
	}
	if recovered.remove(p, -1) || recovered.remove(p, 0) || recovered.remove(p, 3) || recovered.remove(p, 4) {
		t.Fatal("invalid removal accepted")
	}
	go runDownloads(ctx, p, recovered, events, func(context.Context, locations, task, int, *view, func(view)) error {
		t.Error("removed or completed download restarted")
		return nil
	})
	if ev := <-events; ev.end == nil || !ev.ok {
		t.Fatal("empty resume")
	}
}

// 构造删除与正常完成同时发生的时序。已经成功保存的文件和完成计数都应保留。
func TestRemoveRacingCompletion(t *testing.T) {
	p, b := parallelFixture(t)
	b = newTask(b.URLs[:1])
	controls := make(chan itemControl, 1)
	b.controls = controls
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := make(chan event)
	go runDownloads(ctx, p, b, events, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		v.Status = "merging"
		report(*v)
		<-ctx.Done()
		return fakeSave(p, b, i)
	})
	for ev := range events {
		if ev.end != nil {
			if !ev.ok || ev.end.removed(0) || !ev.end.Finished[0] || mediaCount(p.out(b)) != 1 {
				t.Fatal("lost completion", ev.state)
			}
			break
		}
		if ev.state.Status == "merging" {
			controls <- itemControl{Link: 1, Remove: true}
		}
	}
}

// 在任务停止时直接修改续传记录。缺少任务目录、编号异常或无效的删除标记必须被拒绝。
func TestRemoveWhileStopped(t *testing.T) {
	p, b := parallelFixture(t)
	if b.remove(p, 1) || b.removed(1) {
		t.Fatal("removal allowed with no checkpoint directory")
	}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	b.Finished[0] = true
	if !b.remove(p, 1) {
		t.Fatal("removal failed")
	}
	var v = view{Status: "paused", Items: []itemView{{Link: 3, Bytes: 42, Size: 100, Title: "sample"}}}
	b.showStopped(&v, nil)
	if v.Removed != 1 || v.Link != 3 || len(v.Items) != 2 || v.Items[0].Bytes != 42 || v.Items[1].Link != 4 || !slices.Equal(v.Finished, []int{1}) {
		t.Fatal(v)
	}
	b.Removed = []bool{false}
	if p.save(b) != nil {
		t.Fatal("setup failed")
	}
	if _, err := p.load(); err == nil {
		t.Fatal("corrupt removed array accepted")
	}
}

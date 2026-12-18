package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 真实管道中的普通命令可能收到多帧检索和进度信息。意外失败应立即报告，不等到测试超时。
func untilState(t *testing.T, c profileClient, states ...string) view {
	t.Helper()
	for {
		v := c.receive(t)
		for _, s := range states {
			if v.Status == s || v.Phase == s {
				return v
			}
		}
		switch v.Status {
		case "catalog", "preparing", "downloading", "merging", "retrying", "pausing", "cancelling":
		default:
			t.Fatalf("unexpected state %s/%s: %s", v.Status, v.Phase, v.Message)
		}
	}
}

// A 改好位置后，已打开的 B 无须断开重连。没有显式绑定旧目录的新批次使用最新偏好。
func TestNewBatchUsesSharedFolder(t *testing.T) {
	if os.Getenv("VB_BIN") == "" {
		t.Skip("set VB_BIN for local download")
	}
	t.Setenv("NO_PROXY", "*")
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	custom := filepath.Join(base, "Old")
	if err := os.Mkdir(custom, 0700); err != nil {
		t.Fatal(err)
	}
	p := locations{root: filepath.Join(base, "Downloads"), work: filepath.Join(base, "YQ", stateDirectory, "active")}
	if err := p.saveRoot(custom); err != nil {
		t.Fatal(err)
	}
	a := launchProfileClient(t, ctx, base, strings.Repeat("a", 32))
	defer a.close()
	b := launchProfileClient(t, ctx, base, strings.Repeat("b", 32))
	defer b.close()
	if a.waitFor(t, "idle").Folder != custom || b.waitFor(t, "idle").Folder != custom {
		t.Fatal("initial folder not shared")
	}
	clip := string(fixtureMP4(t, 6*8192, "blue"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "one.mp4", time.Time{}, strings.NewReader(clip))
	}))
	defer server.Close()
	b.send(t, request{Action: "search", URLs: []string{server.URL + "/one.mp4"}, Concurrency: 1})
	results := untilState(t, b, "results")
	a.send(t, request{Action: "defaultFolder"})
	if a.waitFor(t, "idle").Folder != p.root {
		t.Fatal("reset failed")
	}
	b.send(t, request{Action: "startSelected", ID: results.ID, Selected: []int{1}, Concurrency: 1, Quality: "best", Folder: custom})
	if refreshed := b.receive(t); refreshed.Status != "idle" || refreshed.Folder != p.root || refreshed.Warning == "" {
		t.Fatal("stale UI started a download without confirming the new location")
	}
	b.send(t, request{Action: "startSelected", ID: results.ID, Selected: []int{1}, Concurrency: 1, Quality: "best"})
	if out := untilState(t, b, "done").Folder; filepath.Dir(out) != p.root {
		t.Error("new batch saved to stale path")
	}
}

func TestRefreshSharedFolderWithoutRestart(t *testing.T) {
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := launchProfileClient(t, ctx, base, strings.Repeat("c", 32))
	defer c.close()
	c.waitFor(t, "idle")
	p := locations{root: filepath.Join(base, "Downloads"), work: filepath.Join(base, "YQ", stateDirectory, "active")}
	if err := p.saveRoot(base); err != nil {
		t.Fatal(err)
	}
	c.send(t, request{Action: "refreshFolder", Folder: p.root})
	v := c.receive(t)
	if v.Status != "idle" || v.Folder != base || !v.Custom || !strings.Contains(v.Warning, base) {
		t.Fatal("stale idle destination", v.Status)
	}
}

// 目录选择碰到另一个窗口已开始解析时，拒绝回执必须对应这一次选择，不能只发无编号提示。
func TestBusyPickerReply(t *testing.T) {
	c := videoCatalog{id: "list", phase: "resolving", cancel: func() {}}
	req := request{Action: "choose", Picker: 42}
	var reply view
	if !c.handle(t.Context(), locations{}, req, func(v view) { reply = v }, func(string) {}) {
		t.Fatal("unexpected picker")
	}
	if reply.Status != "note" || reply.Message == "" || reply.Picker != 42 {
		t.Fatal("missing correlated rejection", reply.Status)
	}
}

// 另一个浏览器修改保存位置时，正在查看设置的窗口应能看见变化，已暂停的旧批次继续使用原位置。
func TestResumeKeepsOriginalFolder(t *testing.T) {
	if os.Getenv("VB_BIN") == "" {
		t.Skip("set VB_BIN for real resume")
	}
	t.Setenv("NO_PROXY", "*")
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	original := filepath.Join(base, "原目录")
	if err := os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("d", 32)
	p := locations{root: filepath.Join(base, "Downloads"), work: filepath.Join(base, "YQ", stateDirectory, "active-"+id)}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(original); err != nil {
		t.Fatal(err)
	}
	clip := string(fixtureMP4(t, 8192, "red"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "sample.mp4", time.Time{}, strings.NewReader(clip))
	}))
	defer srv.Close()
	b := newTask([]string{srv.URL + "/sample.mp4"})
	b.Root, b.Expanded, b.Selection, b.Concurrency = original, true, []int{0}, 1
	if err := p.save(b); err != nil {
		t.Fatal(err)
	}
	c := launchProfileClient(t, ctx, base, id)
	defer c.close()
	if got := c.waitFor(t, "paused"); got.Folder != p.out(b) {
		t.Fatal("incorrect initial folder")
	}
	if err := p.saveRoot(p.root); err != nil {
		t.Fatal(err)
	}
	c.send(t, request{Action: "resume", ID: b.ID, Folder: p.root})
	if got := untilState(t, c, "done"); got.Folder != p.out(b) || mediaCount(p.out(b)) != 1 {
		t.Fatal("a resumed download changed destination")
	}
	c.send(t, request{Action: "reset"})
	if got := c.waitFor(t, "idle"); got.Folder != p.root {
		t.Fatal("stale destination after batch")
	}
}

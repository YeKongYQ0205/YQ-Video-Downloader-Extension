package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHistoryVerifiedOnly(t *testing.T) {
	p, _ := parallelFixture(t)
	var b task
	b = newTask([]string{"https://example.test/long?token=PRIVATE", ep34489})
	b.Expanded, b.Selection = true, []int{5, 0}
	h := p.history(profileA, false)
	if err := p.prepareParts(b.ID); err != nil {
		t.Fatal(err)
	}
	if os.MkdirAll(p.out(b), 0700) != nil || os.MkdirAll(p.work, 0700) != nil {
		t.Fatal("mkdir")
	}
	dst := filepath.Join(p.out(b), "第一话.mp4")
	if os.WriteFile(dst, []byte("video"), 0600) != nil || p.recordOutput(b, 0, dst) != nil {
		t.Fatal("save output")
	}
	b.Finished[0] = true
	if err := p.history(profileA, true).remember(b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.path); !os.IsNotExist(err) {
		t.Fatal("incognito saved history")
	}
	if err := h.remember(b); err != nil {
		t.Fatal(err)
	}
	if err := h.remember(b); err != nil {
		t.Fatal(err)
	}
	rows, err := h.read()
	if err != nil || len(rows) != 1 {
		t.Fatal("unexpected entries", len(rows), err)
	}
	raw, _ := os.ReadFile(h.path)
	if bytes.Contains(raw, []byte("PRIVATE")) || bytes.Contains(raw, []byte("example.test")) {
		t.Fatal("raw links in history")
	}
	check := func(h downloadHistory, want ...int) {
		t.Helper()
		got, err := h.duplicates(b, []int{9, 2})
		if err != nil || !slices.Equal(got, want) {
			t.Fatal("duplicates", got, err)
		}
	}
	check(h, 2)
	check(p.history(profileB, false))
	check(p.history(profileA, true))
	b.Selection[0] = 6
	check(h)
	b.Selection[0] = 5
	if os.WriteFile(dst, []byte("replaced"), 0600) != nil {
		t.Fatal("replace")
	}
	check(h)
	if os.Rename(dst, dst+".moved") != nil {
		t.Fatal("move")
	}
	check(h)
	if err := os.WriteFile(h.path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.duplicates(b, []int{1, 2}); err == nil {
		t.Fatal("accepted corrupt history")
	}
	if content, _ := os.ReadFile(h.path); string(content) != "{" {
		t.Fatal("corrupt data overwritten")
	}
}

// 有效回执允许索引尚未来得及生成。已经存在却无法完整读取的索引不能按“尚未生成”放行。
func TestInvalidArchiveCannotCreateHistory(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/01.mp4"})
	b.Expanded, b.Selection = true, []int{0}
	h := p.history(profileA, false)
	if p.prepareParts(b.ID) != nil || os.MkdirAll(p.work, 0700) != nil || os.MkdirAll(p.out(b), 0700) != nil {
		t.Fatal("test directories")
	}
	file := filepath.Join(p.out(b), "01.mp4")
	if os.WriteFile(file, []byte("video"), 0600) != nil || p.recordOutput(b, 0, file) != nil || p.verifiedCount(b, 0) != 1 {
		t.Fatal("valid receipt before the archive arrives was rejected")
	}
	if err := os.WriteFile(p.archive(b.ID, 0), []byte("one\n"+strings.Repeat("x", 128<<10)), 0600); err != nil {
		t.Fatal(err)
	}
	if p.verifiedCount(b, 0) != 0 {
		t.Error("an unreadable archive was treated as an absent one")
	}
	if err := h.remember(b); err != nil {
		t.Fatal(err)
	}
	if hits, err := h.duplicates(b, []int{1}); err != nil || len(hits) != 0 {
		t.Fatal("invalid item entered history", hits, err)
	}
}

func TestHistoryAdjacentReceipts(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/demo.mp4"})
	b.Expanded, b.Selection = true, []int{0}
	h := p.history(profileA, false)
	if os.MkdirAll(p.work, 0700) != nil || os.MkdirAll(p.out(b), 0700) != nil ||
		os.WriteFile(filepath.Join(p.out(b), "demo.mp4"), []byte("clip"), 0600) != nil {
		t.Fatal("fixture")
	}
	file, err := outputInfo(p.out(b), "demo.mp4")
	if err != nil {
		t.Fatal(err)
	}
	entry := historyEntry{b.historyKey(0), p.root, b.ID, file}
	missing := entry
	missing.File.Name = "missing.mp4"
	if err := saveJSON(h.path, []historyEntry{missing, entry, entry}); err != nil {
		t.Fatal(err)
	}
	if got, err := h.previewDuplicates(b, []int{9}); err != nil || !slices.Equal(got, []int{9}) {
		t.Fatal("same key should find the valid copy once", got, err)
	}
	for _, alter := range []func(*historyEntry){
		func(e *historyEntry) { e.ID = "invalid" },
		func(e *historyEntry) { e.Root = p.work },
		func(e *historyEntry) { e.Key = strings.Repeat("x", 64) },
		func(e *historyEntry) { e.File.Name = "../demo.mp4" },
		func(e *historyEntry) { e.File.Size = 0 },
	} {
		bad := entry
		alter(&bad)
		if err := saveJSON(h.path, []historyEntry{entry, bad, entry}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.read(); err == nil {
			t.Fatal("accepted invalid adjacent receipt")
		}
	}
}

func TestHistoryStableIdentity(t *testing.T) {
	u := biliHome + "video/BV1234567890"
	if historyKey(u+"?p=1", 0, 31) != historyKey(u+"?p=5", 0, 31) || historyKey(u+"?p=1", 0, 31) == historyKey(u+"?p=1", 0, 34) {
		t.Fatal("CID identity")
	}
	if historyKey(ep34489, 0, 0) != historyKey(ep34489+"?from=link", 0, 0) {
		t.Fatal("episode params")
	}
	if historyKey("https://www.douyin.com/video/1234567890", 0, 0) != historyKey("https://www.douyin.com/?modal_id=1234567890", 0, 0) {
		t.Fatal("Douyin URL variants")
	}
	if historyKey("https://example.test/a?clip=1", 0, 0) == historyKey("https://example.test/a?clip=2", 0, 0) {
		t.Fatal("query identifies content")
	}
}

// 通过真实原生消息子进程完成三轮任务，涵盖跨连接保留、跳过、再次下载、旧确认失效。
func TestHistoryAndSpaceSession(t *testing.T) {
	if os.Getenv("VB_BIN") == "" {
		t.Skip("set VB_BIN for cross-batch local download")
	}
	base := t.TempDir()
	t.Setenv("NO_PROXY", "*")
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	var one, two atomic.Int32
	clip := fixtureMP4(t, 5*4096, "blue")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/two.mp4" {
			two.Add(1)
		} else {
			one.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(clip))
	}))
	defer srv.Close()
	c := launchProfileClient(t, ctx, base, profileA)
	search := func() request {
		if !untilState(t, c, "idle").CanPlan {
			t.Fatal("plan missing")
		}
		c.send(t, request{Action: "search", URLs: []string{srv.URL + "/one.mp4", srv.URL + "/two.mp4"}, Concurrency: 2})
		res := untilState(t, c, "results")
		return request{Action: "startSelected", ID: res.ID, Selected: []int{1, 2}, Concurrency: 2, Revision: 7, Round: 2, Ticket: 13}
	}
	req := search()
	req.Selected = []int{1}
	c.send(t, req)
	first := untilState(t, c, "done")
	if first.Completed != 1 {
		t.Fatal("not downloaded")
	}
	c.close()
	c = launchProfileClient(t, ctx, base, profileA)
	req = search()
	one.Store(0)
	two.Store(0)
	req.Action = "plan"
	c.send(t, req)
	view := untilState(t, c, "plan")
	if view.Plan == nil || !slices.Equal(view.Plan.Duplicates, []int{1}) || view.Plan.Confirm || view.Plan.OutputFree == 0 || view.Plan.TempFree == 0 || !view.Plan.Same || view.Revision != 7 || view.Round != 2 || view.Ticket != 13 {
		t.Fatal("wrong plan", view.Plan)
	}
	req.Action = "startSelected"
	c.send(t, req)
	if v := untilState(t, c, "plan"); v.Plan == nil || !v.Plan.Confirm || one.Load() != 0 || two.Load() != 0 {
		t.Fatal("downloaded before confirmation")
	}
	req.Repeat = "skip"
	req.Duplicates = []int{2}
	c.send(t, req)
	if v := untilState(t, c, "plan"); v.Plan == nil || !v.Plan.Confirm {
		t.Fatal("stale confirmation")
	}
	req.Duplicates = []int{1}
	c.send(t, req)
	second := untilState(t, c, "done")
	if second.Completed != 1 || one.Load() != 0 || two.Load() == 0 || mediaCount(second.Folder) != 1 {
		t.Fatal("incorrect skip")
	}
	c.send(t, request{Action: "reset"})
	req = search()
	one.Store(0)
	two.Store(0)
	req.Repeat = "skip"
	req.Duplicates = []int{1, 2}
	c.send(t, req)
	if v := untilState(t, c, "note"); !strings.Contains(v.Message, "跳过") || one.Load()+two.Load() != 0 {
		t.Fatal("all duplicates created a task", v.Message)
	}
	req.Repeat = "again"
	c.send(t, req)
	third := untilState(t, c, "done")
	if third.Completed != 2 || one.Load() == 0 || two.Load() == 0 || third.Folder == first.Folder || mediaCount(first.Folder) != 1 || mediaCount(second.Folder) != 1 || mediaCount(third.Folder) != 2 {
		t.Fatal("redownload did not preserve previous copies")
	}
	c.close()
}

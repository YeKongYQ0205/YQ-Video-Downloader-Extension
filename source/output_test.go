package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// 传输与重试都使用真实调度器，等到最后一帧再检查磁盘和任务。
func runBatchTest(t *testing.T, p locations, b task, fetch downloadAttempt) event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	events := make(chan event, 16)
	go runDownloads(ctx, p, b, events, fetch)
	for {
		select {
		case ev := <-events:
			if ev.end != nil {
				return ev
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for batch")
		}
	}
}

// 缺文件的 .ids 不能锁死任务，无关非空文件不能替补缺失的成品。
func TestArchiveAloneCannotFinish(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/clip.mp4"})
	b.Concurrency, b.Expanded, b.Selection = 1, true, []int{0}
	calls := 0
	noFile := func(_ context.Context, p locations, b task, i int, v *view, report func(view)) error {
		calls++
		return os.WriteFile(p.archive(b.ID, i), []byte("generic clip\n"), 0600)
	}
	first := runBatchTest(t, p, b, noFile)
	if first.ok || first.state.Completed != 0 || first.end.Finished[0] {
		t.Error("an unverified file was marked finished")
	}
	saved, err := p.load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.out(saved), "other.mp4"), []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	calls = 0
	next := runBatchTest(t, p, saved, noFile)
	if next.ok || calls == 0 || next.state.Completed != 0 || next.end.Finished[0] {
		t.Error("unrelated file satisfied the missing output or retry skipped")
	}
}

// 旧队列允许一个链接生成多个成品，但重复回执不能冒充两个文件，也不能继续交给下载工具。
func TestDuplicateReceiptBlocksLegacyRetry(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/list"})
	if p.prepareParts(b.ID) != nil || os.MkdirAll(p.out(b), 0700) != nil || fakeSave(p, b, 0) != nil {
		t.Fatal("fixture")
	}
	files, err := p.readOutputs(b, 0)
	if err != nil || len(files) != 1 || saveJSON(p.receipt(b.ID, 0), append(files, files[0])) != nil ||
		os.WriteFile(p.archive(b.ID, 0), []byte("first\nsecond\n"), 0600) != nil {
		t.Fatal("duplicate receipt")
	}
	calls := 0
	ev := runBatchTest(t, p, b, func(_ context.Context, _ locations, _ task, _ int, _ *view, _ func(view)) error {
		calls++
		return nil
	})
	if calls != 0 || ev.ok || ev.state.Completed != 0 || ev.state.Message != outputConflict {
		t.Fatal("duplicate receipt accepted before transfer", calls, ev.state.Message)
	}
}

// 直接音频链接在检索阶段已经允许，完整落盘后也要正确结算。
func TestDirectAudioOutput(t *testing.T) {
	for _, format := range []struct{ ext, mime, codec string }{
		{"m4a", "audio/mp4", "aac"},
		{"mp3", "audio/mpeg", "libmp3lame"},
	} {
		t.Run(format.ext, func(t *testing.T) { checkDirectAudio(t, format.ext, format.mime, format.codec) })
	}
}

func checkDirectAudio(t *testing.T, ext, mime, codec string) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN for local audio transfer")
	}
	t.Setenv("NO_PROXY", "*")
	dir := t.TempDir()
	name := "clip." + ext
	input := filepath.Join(dir, name)
	cmd := exec.CommandContext(t.Context(), filepath.Join(bin, "ffmpeg.exe"), "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:a", codec, input)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("audio fixture: %s %v", out, err)
	}
	data, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", mime)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	}))
	defer s.Close()
	p, _ := parallelFixture(t)
	p.bin = bin
	list := inspect(t.Context(), p, videoTarget{url: s.URL + "/" + name}, true, "best")
	c := videoCatalog{id: "audio", groups: []inspection{list}}
	c.combine()
	detail := inspect(t.Context(), p, videoTarget{url: s.URL + "/" + name}, false, "best")
	if len(detail.rows) != 1 || detail.rows[0].item.Size != int64(len(data)) || detail.rows[0].item.Status != "resolved" {
		t.Fatal("audio size not resolved")
	}
	c.rows = detail.rows
	b, ok := c.selection(request{ID: "audio", Selected: []int{1}})
	if !ok || b.Estimates[0].Merge || b.Estimates[0].Bytes != int64(len(data)) {
		t.Fatal("wrong audio plan")
	}
	b.Concurrency = 1
	e := runBatchTest(t, p, b, attempt)
	files, _ := filepath.Glob(filepath.Join(p.out(b), "*."+ext))
	if len(files) != 1 {
		t.Fatal("missing audio output")
	}
	got, err := os.ReadFile(files[0])
	if err != nil || !bytes.Equal(data, got) {
		t.Fatal("incomplete audio transfer", err)
	}
	if !e.ok || e.state.Completed != 1 || !e.end.Finished[0] {
		t.Fatal("false failure for complete audio", e.state.Message)
	}
}

// 两个已完成项目中只移走一个，重连后只允许补回缺少的那一项。
func TestRepairOnlyMissingOutput(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN for local output recovery")
	}
	t.Setenv("NO_PROXY", "*")
	var first, second atomic.Int32
	one, two := fixtureMP4(t, 8192, "red"), fixtureMP4(t, 8192, "blue")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content := one
		if r.URL.Path == "/two.mp4" {
			second.Add(1)
			content = two
		} else {
			first.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(content))
	}))
	defer s.Close()
	p, _ := parallelFixture(t)
	p.bin = bin
	b := newTask([]string{s.URL + "/one.mp4", s.URL + "/two.mp4"})
	b.Concurrency, b.Expanded, b.Selection = 2, true, []int{0, 0}
	ev := runBatchTest(t, p, b, attempt)
	if !ev.ok {
		t.Fatal("initial batch", ev.state.Message)
	}
	saved, err := p.load()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(p.out(b), "02*.mp4"))
	if len(files) != 1 {
		t.Fatal("missing second file")
	}
	if err := os.Rename(files[0], filepath.Join(p.out(b), "unrelated.mp4")); err != nil {
		t.Fatal(err)
	}
	first.Store(0)
	second.Store(0)
	ev = runBatchTest(t, p, saved, attempt)
	if !ev.ok || first.Load() != 0 || second.Load() == 0 || ev.state.Completed != 2 {
		t.Fatal("wrong file retried", first.Load(), second.Load(), ev.state.Message)
	}
	data, err := os.ReadFile(files[0])
	if err != nil || !bytes.Equal(data, two) {
		t.Fatal("missing file was not repaired", err)
	}
	untouched, err := os.ReadFile(filepath.Join(p.out(b), "unrelated.mp4"))
	if err != nil || !bytes.Equal(data, untouched) {
		t.Fatal("unrelated file changed")
	}
}

// 重试时同名文件变空或被替换，程序必须停下并提示，不能覆盖或仅按名称采信。
func TestChangedOutputProtected(t *testing.T) {
	for _, data := range []string{"", "replacement"} {
		p, _ := parallelFixture(t)
		b := newTask([]string{"https://example.test/one.mp4"})
		b.Expanded, b.Selection = true, []int{0}
		n := 0
		fetch := func(_ context.Context, p locations, b task, i int, _ *view, _ func(view)) error {
			n++
			return fakeSave(p, b, i)
		}
		ev := runBatchTest(t, p, b, fetch)
		if !ev.ok {
			t.Fatal("setup failed")
		}
		file := filepath.Join(p.out(b), "01 - sample.mp4")
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		ev = runBatchTest(t, p, *ev.end, fetch)
		after, err := os.ReadFile(file)
		if err != nil || string(after) != data || n != 1 || ev.ok || ev.state.Completed != 0 || ev.end.Finished[0] || ev.end.failure(0) != outputConflict {
			t.Fatal("changed file not protected", err, ev.state.Message, n)
		}
	}
}

// 已收到最终路径的单项在移动后崩溃，归档或完成标志可能还没有写入。
// 人工恢复时应直接核验该成品，避免再次请求或覆盖文件。
func TestRecoverAfterOutputMove(t *testing.T) {
	for _, hasArchive := range []bool{false, true} {
		p, _ := parallelFixture(t)
		b := newTask([]string{"https://example.test/one.mp4"})
		b.Expanded, b.Selection = true, []int{0}
		if p.prepareParts(b.ID) != nil || os.MkdirAll(p.out(b), 0700) != nil {
			t.Fatal("setup")
		}
		path := filepath.Join(p.out(b), "音频 [01] & 片段.mp3")
		if os.WriteFile(path, []byte("sound"), 0600) != nil || p.recordOutput(b, 0, path) != nil {
			t.Fatal("record")
		}
		if hasArchive && os.WriteFile(p.archive(b.ID, 0), []byte("generic one\n"), 0600) != nil {
			t.Fatal("archive")
		}
		attempts := 0
		ev := runBatchTest(t, p, b, func(_ context.Context, p locations, b task, i int, v *view, _ func(view)) error {
			attempts++
			v.Message = "重复请求"
			return os.ErrInvalid
		})
		if !ev.ok || ev.state.Completed != 1 || attempts != 0 {
			t.Errorf("archive=%v, attempted=%d, %s", hasArchive, attempts, ev.state.Message)
		}
	}
}

// 旧版本只有归档，没有成品清单。如果重试时下载器仅跳过同名文件，不能把它认作新下载。
func TestLegacyUnknownOutput(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/one.mp4"})
	b.Expanded, b.Selection, b.Finished[0] = true, []int{0}, true
	if p.prepareParts(b.ID) != nil || os.MkdirAll(p.out(b), 0700) != nil {
		t.Fatal("setup")
	}
	path := filepath.Join(p.out(b), "one.mp4")
	if os.WriteFile(path, []byte("personal file"), 0600) != nil || os.WriteFile(p.archive(b.ID, 0), []byte("generic one\n"), 0600) != nil {
		t.Fatal("old output")
	}
	ev := runBatchTest(t, p, b, func(_ context.Context, p locations, b task, i int, v *view, _ func(view)) error {
		if err := os.WriteFile(p.archive(b.ID, i), []byte("generic one\n"), 0600); err != nil {
			return err
		}
		err := p.recordOutput(b, i, path)
		if err != nil {
			v.Message = err.Error()
		}
		return err
	})
	got, err := os.ReadFile(path)
	if ev.ok || ev.state.Completed != 0 || err != nil || string(got) != "personal file" || ev.end.failure(0) != outputConflict {
		t.Fatal("trusted unverified pre-existing file", ev.state.Message)
	}
}

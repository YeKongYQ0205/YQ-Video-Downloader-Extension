package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 每次连接都启动独立的测试进程，沿用真实的消息管道和跨进程锁。只替换数据与工具所在目录。
func TestProfileSessionProcess(t *testing.T) {
	base := os.Getenv("YQ_TEST_PROFILE_ROOT")
	if base == "" {
		t.Skip("由多浏览器测试启动")
	}
	serveBrowser(locations{
		root: filepath.Join(base, "Downloads"),
		work: filepath.Join(base, "YQ", stateDirectory, "active"),
		bin:  os.Getenv("VB_BIN"),
	}, 0)
}

type profileClient struct {
	in    io.Writer
	out   io.Reader
	close func()
}

func startProfileHost(t *testing.T, ctx context.Context, base, bin string) profileClient {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProfileSessionProcess$")
	cmd.Env = append(os.Environ(), "YQ_TEST_PROFILE_ROOT="+base, "VB_BIN="+bin)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	client := profileClient{in, out, sync.OnceFunc(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error("native session", err)
		}
	})}
	t.Cleanup(client.close)
	return client
}

func launchProfileClient(t *testing.T, ctx context.Context, base, id string) profileClient {
	t.Helper()
	client := startProfileHost(t, ctx, base, os.Getenv("VB_BIN"))
	first := client.receive(t)
	if !first.NeedsProfile {
		t.Fatalf("host did not ask for a profile before accessing tasks: %s", first.Status)
	}
	client.send(t, request{Action: "profile", ID: id})
	return client
}

func (c profileClient) send(t *testing.T, req request) {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(c.in, binary.LittleEndian, uint32(len(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := c.in.Write(data); err != nil {
		t.Fatal(err)
	}
}

// 只等待连接首帧。此时仍未提交配置标识，测试不会读取或接管用户任务。
func toolHandshake(t *testing.T, bin string) (view, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	client := startProfileHost(t, ctx, t.TempDir(), bin)
	return client.receive(t), client.close
}

func TestBrowserRejectsReplacedTools(t *testing.T) {
	bin := t.TempDir()
	names := []string{"yt-dlp.exe", "ffmpeg.exe", "ffprobe.exe"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("invalid"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first, closeHost := toolHandshake(t, bin)
	if first.NeedsProfile || first.Status != "blocked" || first.Message == "" || strings.Contains(first.Message, bin) {
		t.Fatal("unverified tools admitted or a local path was disclosed")
	}
	closeHost()
	for _, name := range names {
		if !strings.Contains(first.Message, name) {
			t.Errorf("unreported invalid tool %s", name)
		}
	}
	// 同进程核对失败后，必须立即释放全部已取得的句柄。
	if release, err := lockVerifiedTools(bin); err == nil || release != nil {
		t.Fatal("invalid files passed verification")
	}
	for _, name := range names {
		f, err := os.OpenFile(filepath.Join(bin, name), os.O_WRONLY, 0)
		if err != nil {
			t.Fatal("lock still held after failure", err)
		}
		f.Close()
	}
}

// 用随包工具的临时副本检查连接期间的写保护、断开释放以及等长替换后的重新校验。
func TestBrowserPinsVerifiedTools(t *testing.T) {
	src := os.Getenv("VB_BIN")
	if src == "" {
		t.Skip("set VB_BIN for native tool integrity checks")
	}
	bin := t.TempDir()
	names := []string{"yt-dlp.exe", "ffmpeg.exe", "ffprobe.exe"}
	for _, name := range names {
		f, err := os.Open(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.Create(filepath.Join(bin, name))
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		_, err = io.Copy(dst, f)
		f.Close()
		if dst.Close() != nil || err != nil {
			t.Fatal("copy tools", err)
		}
	}
	first, closeHost := toolHandshake(t, bin)
	if !first.NeedsProfile {
		t.Fatal("verified tools rejected")
	}
	for _, name := range names {
		if f, err := os.OpenFile(filepath.Join(bin, name), os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Error("write access during session", name)
		}
	}
	closeHost()
	f, err := os.OpenFile(filepath.Join(bin, names[0]), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write([]byte("XX"))
	if f.Close() != nil || err != nil {
		t.Fatal("could not modify test copy")
	}
	if first, _ := toolHandshake(t, bin); first.NeedsProfile || first.Status != "blocked" {
		t.Fatal("accepted a changed executable with the original size")
	}
}

func (c profileClient) receive(t *testing.T) view {
	t.Helper()
	var size uint32
	if err := binary.Read(c.out, binary.LittleEndian, &size); err != nil || size == 0 || size > 1024*1024 {
		t.Fatal("invalid host frame", size, err)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(c.out, data); err != nil {
		t.Fatal(err)
	}
	var v view
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (c profileClient) waitFor(t *testing.T, status string) view {
	t.Helper()
	for {
		v := c.receive(t)
		if v.Status == status && (status != "downloading" || v.Bytes > 0) {
			return v
		}
		switch v.Status {
		case "preparing", "downloading", "merging", "pausing", "cancelling":
		default:
			t.Fatalf("waiting for %s, got %s: %s", status, v.Status, v.Message)
		}
	}
}

// 两路同名文件真正开始写入后才暂停 A。A 重连和取消时 B 必须仍能暂停、重连、续传并保存原内容。
func TestConcurrentProfileDownloads(t *testing.T) {
	if os.Getenv("VB_BIN") == "" {
		t.Skip("set VB_BIN to test simultaneous browser sessions")
	}
	t.Setenv("NO_PROXY", "*")
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	release := make(chan struct{})
	var resumed atomic.Int32
	first := fixtureMP4(t, 1<<20, "red")
	second := fixtureMP4(t, 1<<20, "blue")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content := first
		if r.URL.Path == "/b/clip.mp4" {
			content = second
		}
		w.Header().Set("Content-Type", "video/mp4")
		select {
		case <-release:
			// 重新从零下载也能得到正确文件，必须确认 B 真正复用了未完成的分片。
			start, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")
			if n, _ := strconv.Atoi(start); n > 0 && r.URL.Path == "/b/clip.mp4" {
				resumed.Add(1)
			}
			http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(content))
			return
		default:
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		if r.Method == http.MethodHead {
			return
		}
		// 留住传输，避免两个小文件在浏览器发出暂停命令前就已下载完成。
		w.Write(content[:256<<10])
		select {
		case <-r.Context().Done():
		case <-ctx.Done():
		}
	}))
	t.Cleanup(server.Close)

	idA, idB := strings.Repeat("a", 32), strings.Repeat("b", 32)
	a, b := launchProfileClient(t, ctx, base, idA), launchProfileClient(t, ctx, base, idB)
	a.waitFor(t, "idle")
	b.waitFor(t, "idle")
	duplicate := launchProfileClient(t, ctx, base, idA)
	duplicate.waitFor(t, "blocked")
	duplicate.close()
	a.send(t, request{Action: "start", URLs: []string{server.URL + "/a/clip.mp4"}})
	b.send(t, request{Action: "start", URLs: []string{server.URL + "/b/clip.mp4"}})
	va, vb := a.waitFor(t, "downloading"), b.waitFor(t, "downloading")
	if va.ID == vb.ID || va.Folder == vb.Folder {
		t.Fatal("distinct profiles used the same batch or destination")
	}
	a.send(t, request{Action: "pause", ID: va.ID})
	a.waitFor(t, "paused")
	a.close()
	a = launchProfileClient(t, ctx, base, idA)
	if got := a.waitFor(t, "paused"); got.ID != va.ID || got.Folder != va.Folder {
		t.Fatal("profile A did not recover its own task")
	}
	a.send(t, request{Action: "cancel", ID: va.ID, Confirmed: true})
	a.waitFor(t, "idle")
	b.send(t, request{Action: "pause", ID: vb.ID})
	b.waitFor(t, "paused")
	b.close()
	b = launchProfileClient(t, ctx, base, idB)
	if got := b.waitFor(t, "paused"); got.ID != vb.ID || got.Folder != vb.Folder {
		t.Fatal("cancelling A damaged B's checkpoint")
	}
	close(release)
	b.send(t, request{Action: "resume", ID: vb.ID})
	done := b.waitFor(t, "done")
	if resumed.Load() == 0 {
		t.Fatal("B restarted from the beginning after A was cancelled")
	}
	files, err := filepath.Glob(filepath.Join(vb.Folder, "*.mp4"))
	if err != nil || done.Folder != vb.Folder || done.Completed != 1 || len(files) != 1 || mediaCount(va.Folder) != 0 {
		t.Fatal("unexpected media after cancellation and resume", err)
	}
	if data, err := os.ReadFile(files[0]); err != nil || !bytes.Equal(data, second) {
		t.Fatal("profile B output was mixed up or incomplete", err)
	}
}

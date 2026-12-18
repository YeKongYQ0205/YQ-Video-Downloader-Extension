package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dyHTTPBody(status int, b []byte) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"video/mp4"}}, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b))}
}

// 传输等待响应期间，分片可能已不再独占。无论是完整响应还是续写，都不能改动另一份文件。
func TestDouyinRejectsSharedPartBeforeWrite(t *testing.T) {
	data := []byte("\x00\x00\x00\x18ftypisom1234567890")
	for _, status := range []int{http.StatusOK, http.StatusPartialContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "video.part")
			other := filepath.Join(dir, "keep.dat")
			if err := os.WriteFile(path, data[:12], 0600); err != nil {
				t.Fatal(err)
			}
			piece := dyPiece{size: int64(len(data)), fileID: "track", urls: []string{dyFile}}
			rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
				if err := os.Link(path, other); err != nil {
					t.Skip("hard links unavailable", err)
				}
				if status == http.StatusOK {
					return dyHTTPBody(status, data), nil
				}
				res := dyHTTPBody(status, data[12:])
				res.Header.Set("Content-Range", "bytes 12-21/22")
				return res, nil
			})
			if err := dyFetch(t.Context(), rt, piece, path, func(int64) {}); err != dyStorage {
				t.Errorf("expected a storage error, got %v", err)
			}
			if got, err := os.ReadFile(other); err != nil || !bytes.Equal(got, data[:12]) {
				t.Error("shared file changed")
			}
		})
	}
}

// 同一稳定文件标识下，首路只收到一部分，备用线路应按原始字节偏移继续。
func TestDouyinTransferResume(t *testing.T) {
	src := append([]byte("\x00\x00\x00\x18ftypisom"), bytes.Repeat([]byte("A"), 256)...)
	for _, ignoreRange := range []bool{false, true} {
		dir := t.TempDir()
		piece := dyPiece{size: int64(len(src)), fileID: "same-track", urls: []string{dyFile, dyFile + "-backup"}}
		path := filepath.Join(dir, "sample.part")
		calls := 0
		rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Cookie") != "" || req.Header.Get("Referer") != "https://www.douyin.com/" {
				t.Fatal("unexpected headers")
			}
			calls++
			if calls == 1 {
				res := dyHTTPBody(200, src[:80])
				res.ContentLength = int64(len(src))
				return res, nil
			}
			if req.URL.String() != piece.urls[1] || req.Header.Get("Range") != "bytes=80-" {
				t.Fatal("bad resume offset or mirror")
			}
			if ignoreRange {
				return dyHTTPBody(200, src), nil
			}
			res := dyHTTPBody(206, src[80:])
			res.Header.Set("Content-Range", fmt.Sprintf("bytes 80-%d/%d", len(src)-1, len(src)))
			return res, nil
		})
		if err := dyFetch(t.Context(), rt, piece, path, func(int64) {}); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		if calls != 2 || !bytes.Equal(src, got) {
			t.Fatal("wrong file after resume")
		}
		if err := dyFetch(t.Context(), rt, piece, path, func(int64) {}); err != nil || calls != 2 {
			t.Fatal("complete file was requested twice")
		}
	}
}

// 无文件标识时不跨地址拼接。即使标识相同，206 的强校验器变化也要重新取全量文件。
func TestDouyinMirrorVersionChange(t *testing.T) {
	a := append([]byte("\x00\x00\x00\x18ftypisom"), bytes.Repeat([]byte("A"), 256)...)
	b := append([]byte("\x00\x00\x00\x18ftypisom"), bytes.Repeat([]byte("B"), 256)...)
	for _, id := range []string{"", "same-id"} {
		path := filepath.Join(t.TempDir(), "clip.part")
		piece := dyPiece{size: int64(len(a)), fileID: id, urls: []string{dyFile, dyFile + "-backup"}}
		calls := 0
		rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls > 3 {
				t.Fatal("无限重试")
			}
			if calls == 1 {
				res := dyHTTPBody(200, a[:80])
				res.ContentLength = int64(len(a))
				res.Header.Set("ETag", `"first"`)
				return res, nil
			}
			if req.Header.Get("Range") != "" {
				if id == "" {
					t.Error("不同来源且无文件标识，仍请求了分段")
				}
				res := dyHTTPBody(206, b[80:])
				res.Header.Set("ETag", `"second"`)
				res.Header.Set("Content-Range", fmt.Sprintf("bytes 80-%d/%d", len(b)-1, len(b)))
				return res, nil
			}
			return dyHTTPBody(200, b), nil
		})
		err := dyFetch(t.Context(), rt, piece, path, func(int64) {})
		got, readErr := os.ReadFile(path)
		if err != nil || readErr != nil || !bytes.Equal(got, b) {
			t.Errorf("混合了主备文件 id=%q calls=%d err=%v", id, calls, err)
		}
	}
}

func TestDouyinUnknownSizeAndRangeEnd(t *testing.T) {
	data := append([]byte("\x00\x00\x00\x18ftypisom"), bytes.Repeat([]byte("A"), 256)...)
	for _, mode := range []string{"known-after-get", "legacy-416", "mismatch-416"} {
		t.Run(mode, func(t *testing.T) {
			piece := dyPiece{fileID: "stable", urls: []string{dyFile}}
			path := piece.path(t.TempDir(), dyOne, "v")
			calls := 0
			rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 2 {
					t.Fatal("不应反复请求文件末尾")
				}
				if req.Header.Get("Range") != "" {
					total := len(data)
					if mode == "mismatch-416" {
						total++
					}
					res := dyHTTPBody(416, nil)
					res.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", total))
					return res, nil
				}
				return dyHTTPBody(200, data), nil
			})
			if mode == "known-after-get" {
				if err := dyFetch(t.Context(), rt, piece, path, func(int64) {}); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			err := dyFetch(t.Context(), rt, piece, path, func(int64) {})
			want := 1
			if mode == "mismatch-416" {
				want = 2
			}
			if err != nil || calls != want {
				t.Fatalf("请求次数 %d want %d err %v", calls, want, err)
			}
		})
	}
}

// 断点只记录摘要。无文件 ID 但同地址有强校验器时可以安全续接。
func TestDouyinSameResourceValidator(t *testing.T) {
	data := append([]byte("\x00\x00\x00\x18ftypisom"), bytes.Repeat([]byte("A"), 256)...)
	path := filepath.Join(t.TempDir(), "clip.part")
	part := dyPiece{urls: []string{dyFile}}
	calls := 0
	rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
		calls++
		res := dyHTTPBody(200, data[:80])
		res.ContentLength = int64(len(data))
		if calls == 2 {
			if req.Header.Get("Range") != "bytes=80-" {
				t.Fatal("未复用原地址的可信断点")
			}
			res = dyHTTPBody(206, data[80:])
			res.Header.Set("Content-Range", fmt.Sprintf("bytes 80-%d/%d", len(data)-1, len(data)))
		}
		res.Header.Set("ETag", `"fixture-validator"`)
		return res, nil
	})
	if dyFetch(t.Context(), rt, part, path, func(int64) {}) == nil {
		t.Fatal("截断应返回失败")
	}
	meta, err := os.ReadFile(path + ".json")
	if err != nil || bytes.Contains(meta, []byte("fixture-validator")) || bytes.Contains(meta, []byte("https:")) {
		t.Fatal("不应保存临时地址或原始校验值")
	}
	if err := dyFetch(t.Context(), rt, part, path, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if calls != 2 || !bytes.Equal(data, got) {
		t.Fatal("续接字节不符")
	}
}

// 即使初始地址受信，也不能跟随到其他站点。拒绝 HTML 错误页和错误区间，不写入任意内容。
func TestDouyinTransferBoundaries(t *testing.T) {
	for _, status := range []int{302, 403, 200, 206} {
		calls := 0
		path := filepath.Join(t.TempDir(), "sample.part")
		rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls != 1 {
				t.Fatal("followed external redirect")
			}
			r := dyHTTPBody(status, []byte("<html>fake video</html>"))
			r.Header.Set("Location", "https://invalid.example/private")
			r.Header.Set("Content-Range", "bytes 1-23/24")
			return r, nil
		})
		err := dyFetch(t.Context(), rt, dyPiece{urls: []string{dyFile}}, path, func(int64) {})
		if err == nil || strings.Contains(err.Error(), "ephemeral") || calls != 1 {
			t.Error("untrusted reply accepted or URL leaked", status)
		}
		if b, _ := os.ReadFile(path); len(b) != 0 {
			t.Fatal("wrote invalid content")
		}
	}
}

func TestDouyinTransferMedia(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN for FFmpeg transfer test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	dir := t.TempDir()
	generate := func(name string, args ...string) []byte {
		path := filepath.Join(dir, name)
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "ffmpeg.exe"), append(append([]string{"-nostdin", "-v", "error"}, args...), path)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg test media: %s, %v", out, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) < 100 {
			t.Fatal("test video missing")
		}
		return data
	}
	src := generate("src.mp4", "-f", "lavfi", "-i", "testsrc2=size=360x640:rate=12:duration=2", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:v", "mpeg4", "-q:v", "9", "-c:a", "aac", "-threads", "2", "-shortest")
	vid := generate("v.mp4", "-i", filepath.Join(dir, "src.mp4"), "-an", "-c", "copy")
	aud := generate("a.m4a", "-i", filepath.Join(dir, "src.mp4"), "-vn", "-c", "copy")
	for _, mode := range []string{"mp4", "split", "truncated", "missing-audio", "silent", "no-audio", "wrong-resolution", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			p, _ := parallelFixture(t)
			p.bin = bin
			task := newTask([]string{dyPage})
			if p.prepareParts(task.ID) != nil || os.MkdirAll(p.out(task), 0700) != nil {
				t.Fatal("prepare")
			}
			split := mode == "split" || mode == "no-audio"
			video, audio := src, aud
			if split || mode == "missing-audio" || mode == "silent" {
				video = vid
			}
			if mode == "no-audio" {
				audio = vid
			}
			track := douyinTrack{Width: 360, Height: 640, Codec: "unknown", FileID: "video", URLs: []string{dyFile}, Size: int64(len(video)), Split: split}
			track.NeedAudio = mode != "silent"
			if split {
				track.Audio = &douyinAudio{FileID: "audio", URLs: []string{dyFile + "-audio"}, Size: int64(len(audio))}
			}
			duration := int64(2000)
			if mode == "truncated" {
				duration = 120000
			}
			if mode == "wrong-resolution" {
				track.Width = 1080
			}
			play := dySession(ctx, func(_ context.Context, q douyinQuery) douyinResult {
				return douyinResult{ID: q.ID, State: "ok", Duration: duration, Title: " ..\\..\\danger<>/:*? 测试 ", Tracks: []douyinTrack{track}}
			})
			run, stop := context.WithCancel(play)
			defer stop()
			rt := dyTestHTTP(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == dyFile {
					return dyHTTPBody(200, video), nil
				}
				return dyHTTPBody(200, audio), nil
			})
			v := view{Link: 1, Links: 1}
			fn := func(s view) {
				if mode == "cancel" && s.Status == "downloading" {
					stop()
				}
			}
			err := douyinAttempt(run, p, task, 0, &v, fn, rt)
			ok := mode == "split" || mode == "mp4" || mode == "silent"
			if (err == nil) != ok || strings.Contains(v.Message, "ephemeral") {
				t.Fatalf("unexpected result %v %q", err, v.Message)
			}
			if (mediaCount(p.out(task)) == 1) != ok || (archiveCount(p.archive(task.ID, 0)) == 1) != ok {
				t.Fatal("invalid completion status")
			}
			if !ok {
				return
			}
			files, _ := filepath.Glob(filepath.Join(p.out(task), "*.mp4"))
			if len(files) != 1 || !strings.Contains(filepath.Base(files[0]), dyOne) {
				t.Fatal("output name lost ID")
			}
			got, _ := os.ReadFile(files[0])
			if !split && !bytes.Equal(video, got) {
				t.Fatal("full MP4 was modified")
			}
			if err := douyinAttempt(run, p, task, 0, &v, fn, rt); err != nil || archiveCount(p.archive(task.ID, 0)) != 1 || mediaCount(p.out(task)) != 1 {
				t.Fatal("duplicate after retry")
			}
		})
	}
}

// 移动成品和保存归档之间断电，重试时只认可字节相同的成品，绝不覆盖同名的其他文件。
func TestDouyinPublishResume(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "file.part"), filepath.Join(dir, "same.mp4")
	if os.WriteFile(src, []byte("same"), 0600) != nil || os.WriteFile(dst, []byte("mine"), 0600) != nil {
		t.Fatal("setup")
	}
	if dyPublish(t.Context(), src, dst) == nil {
		t.Fatal("replaced existing file")
	}
	data, _ := os.ReadFile(dst)
	if string(data) != "mine" {
		t.Fatal("overwritten")
	}
	if os.WriteFile(src, data, 0600) != nil || dyPublish(t.Context(), src, dst) != nil {
		t.Fatal("could not confirm previously saved file")
	}
}

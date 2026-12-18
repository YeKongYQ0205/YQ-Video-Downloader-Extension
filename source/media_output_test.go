package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 真实的两秒 MP4。追加合法的 free 盒，保留容量、分段续传等测试所需的固定字节数。
func fixtureMP4(t *testing.T, length int, color string) []byte {
	t.Helper()
	p := locations{bin: os.Getenv("VB_BIN")}
	if p.bin == "" {
		t.Skip("set VB_BIN for local MP4 fixture")
	}
	path := filepath.Join(t.TempDir(), "sample.mp4")
	if err := dyTool(t.Context(), p, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=c="+color+":s=320x180:r=12:d=2", "-c:v", "mpeg4", path).Run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data)+8 > length {
		t.Fatal("无法生成指定长度的媒体样本", err, len(data), length)
	}
	pad := make([]byte, length-len(data))
	binary.BigEndian.PutUint32(pad[:4], uint32(len(pad)))
	copy(pad[4:8], "free")
	return append(data, pad...)
}

// 即使短响应在 GET 内部自洽、甚至仍有可播放的容器，也不能伪造成功回执。
// 重试时必须能使用新响应，不得因旧 .ids 或 ready 文件永远跳过。
func TestRejectInvalidMediaAndRepair(t *testing.T) {
	p, _ := parallelFixture(t)
	p.bin = os.Getenv("VB_BIN")
	t.Setenv("NO_PROXY", "*")
	good := fixtureMP4(t, 32768, "blue")
	for _, tc := range []struct {
		name, naming string
		body         []byte
	}{
		{"short", "", good[:16384]},
		{"named", "{标题} {画质} {编码}", good[:2000]},
		{"fake", "", bytes.Repeat([]byte("x"), len(good))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fixed atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := good
				if r.Method != "HEAD" && !fixed.Load() {
					body = tc.body
				}
				w.Header().Set("Content-Type", "video/mp4")
				http.ServeContent(w, r, "sample.mp4", time.Time{}, bytes.NewReader(body))
			}))
			defer server.Close()
			target := videoTarget{url: server.URL + "/sample.mp4"}
			c := videoCatalog{id: "media", rows: inspect(t.Context(), p, target, false, "best").rows}
			b, ok := c.selection(request{ID: c.id, Selected: []int{1}, Naming: tc.naming})
			if !ok || b.Estimates[0].Bytes != int64(len(good)) || b.Estimates[0].Estimated {
				t.Fatal("missing exact direct size")
			}
			b.Concurrency = 1
			ev := runBatchTest(t, p, b, attempt)
			h := p.history(profileA, false)
			if err := h.remember(*ev.end); err != nil {
				t.Fatal(err)
			}
			dups, err := h.duplicates(b, []int{1})
			if ev.ok || ev.state.Completed != 0 || mediaCount(p.out(b)) != 0 || err != nil || len(dups) != 0 || ev.end.failure(0) == "" {
				t.Fatalf("不完整文件出现在成品或历史 completed=%d dups=%v err=%v", ev.state.Completed, dups, err)
			}
			fixed.Store(true)
			saved, err := p.load()
			if err != nil {
				t.Fatal(err)
			}
			saved.resumeOnly(0)
			okEvent := runBatchTest(t, p, saved, attempt)
			files, _ := filepath.Glob(filepath.Join(p.out(b), "*.mp4"))
			if !okEvent.ok || okEvent.state.Completed != 1 || len(files) != 1 {
				t.Fatal("修复后仍无法重试", okEvent.state.Message)
			}
			got, err := os.ReadFile(files[0])
			if err != nil || !bytes.Equal(got, good) {
				t.Fatal("重试成品不符", err)
			}
		})
	}
}

// 媒体传输期间归档路径可能已经变化，写入新索引不能截断另一份文件。
func TestDouyinArchiveDoesNotOverwriteSharedFile(t *testing.T) {
	p, _ := parallelFixture(t)
	other := filepath.Join(p.bin, "keep.dat")
	p.bin = os.Getenv("VB_BIN")
	good := fixtureMP4(t, 8192, "red")
	b := newTask([]string{dyPage})
	b.Concurrency, b.Expanded, b.Selection = 1, true, []int{0}
	if p.prepareParts(b.ID) != nil || os.MkdirAll(p.out(b), 0700) != nil {
		t.Fatal("prepare")
	}
	src := filepath.Join(p.parts(b.ID), "test.part")
	if os.WriteFile(src, good, 0600) != nil || os.WriteFile(other, []byte("keep"), 0600) != nil {
		t.Fatal("fixtures")
	}
	if err := os.Link(other, p.archive(b.ID, 0)); err != nil {
		t.Skip("hard links unavailable", err)
	}
	plan := douyinPlan{id: dyOne, track: douyinTrack{Width: 320, Height: 180}, duration: 2000, item: itemView{Title: "离线"}}
	err := dyFinish(t.Context(), p, b, 0, plan, []string{src})
	if err != nil && err != dyStorage {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(other); err != nil || string(got) != "keep" {
		t.Error("archive damaged unrelated data")
	}
}

// 在移动成功后模拟回执未写入。只有本任务移入的原文件能跳过重新请求。
func TestRecoverMovedFileRequiresIdentity(t *testing.T) {
	for _, changed := range []bool{false, true} {
		p, _ := parallelFixture(t)
		p.bin = os.Getenv("VB_BIN")
		good := fixtureMP4(t, 8192, "red")
		b := newTask([]string{dyPage})
		b.Concurrency, b.Expanded, b.Selection = 1, true, []int{0}
		if p.prepareParts(b.ID) != nil || os.MkdirAll(p.out(b), 0700) != nil {
			t.Fatal("prepare")
		}
		src := filepath.Join(p.parts(b.ID), "test.part")
		if err := os.WriteFile(src, good, 0600); err != nil {
			t.Fatal(err)
		}
		plan := douyinPlan{id: dyOne, track: douyinTrack{Width: 320, Height: 180}, duration: 2000, item: itemView{Title: "离线"}}
		if err := dyFinish(t.Context(), p, b, 0, plan, []string{src}); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(p.out(b), dyName(b, 0, plan))
		receipt := p.receipt(b.ID, 0)
		if err := os.Rename(receipt, receipt+".interrupted"); err != nil {
			t.Fatal(err)
		}
		if changed {
			st, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			if os.Rename(dst, dst+".from-host") != nil || os.WriteFile(dst, good, 0600) != nil || os.Chtimes(dst, st.ModTime(), st.ModTime()) != nil {
				t.Fatal("replace")
			}
		}
		attempts := 0
		ev := runBatchTest(t, p, b, func(_ context.Context, _ locations, _ task, _ int, v *view, _ func(view)) error {
			attempts++
			v.Message = "不应重新传输"
			return errors.New(v.Message)
		})
		if attempts != 0 || ev.ok == changed || changed && ev.end.failure(0) != outputConflict {
			t.Errorf("changed=%t attempts=%d ok=%t reason=%s", changed, attempts, ev.ok, ev.end.failure(0))
		}
	}
}

func TestExactSizeOnlyForOriginalBytes(t *testing.T) {
	b := newTask([]string{"https://example.test/sample.mp4"})
	b.Expanded, b.Selection = true, []int{0}
	for _, e := range []sizeEstimate{{Bytes: 123, Direct: true, Estimated: true}, {Bytes: 123, Merge: true}, {Bytes: 123}} {
		b.Estimates = []sizeEstimate{e}
		if b.exactBytes(0, ".mp4") != 0 {
			t.Fatal("不能强制比较估算、合并或旧任务的大小")
		}
	}
	b.Estimates = []sizeEstimate{{Bytes: 123, Direct: true}}
	if b.exactBytes(0, ".mp4") != 123 || b.exactBytes(0, ".webm") != 0 {
		t.Fatal("原始文件与转封装文件混淆")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "42")
		w.Header().Set("Content-Encoding", "gzip")
	}))
	defer s.Close()
	if _, ok := mediaHeaders(t.Context(), s.URL+"/sample.mp4", ""); ok {
		t.Fatal("压缩响应的长度不等于原始文件大小")
	}
}

// 使用独立目录测试默认命名跨盘交付。指定第二临时盘时，系统临时目录与该目录必须在不同卷上。
func TestMediaDeliveryAndRecoveryOnDestinationVolume(t *testing.T) {
	p, _ := parallelFixture(t)
	p.bin = os.Getenv("VB_BIN")
	good := fixtureMP4(t, 8192, "blue")
	other := os.Getenv("YQ_TEST_SECOND_TEMP")
	if other != "" {
		t.Setenv("TMP", other)
	}
	t.Run("move", func(t *testing.T) {
		b := newTask([]string{"https://example.test/clip.mp4"})
		b.Expanded, b.Selection, b.Concurrency, b.Root = true, []int{0}, 1, t.TempDir()
		cross := !strings.EqualFold(filepath.VolumeName(b.Root), filepath.VolumeName(p.root))
		if other != "" && !cross {
			t.Fatal("没有使用独立测试卷")
		}
		t.Logf("cross volume=%t", cross)
		if p.prepareParts(b.ID) != nil || os.MkdirAll(p.out(b), 0700) != nil || os.MkdirAll(p.readyDir(b, 0), 0700) != nil {
			t.Fatal("prepare")
		}
		staged := filepath.Join(p.readyDir(b, 0), "片名.mp4")
		if err := os.WriteFile(staged, good, 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.finishMedia(t.Context(), b, 0, staged, downloadCommand{}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(staged); !os.IsNotExist(err) {
			t.Fatal("默认下载跨盘复制后未释放暂存文件")
		}
		dst := filepath.Join(p.out(b), "片名.mp4")
		got, err := os.ReadFile(dst)
		if err != nil || !bytes.Equal(got, good) {
			t.Fatal("目标文件缺失或内容不一致")
		}
		if err := os.Rename(p.receipt(b.ID, 0), p.receipt(b.ID, 0)+".interrupted"); err != nil {
			t.Fatal(err)
		}
		if ready, err := p.prepareOutput(b, 0); err != nil || !ready || p.verifiedCount(b, 0) != 1 {
			t.Fatal("跨盘恢复未能核对目标卷文件", err)
		}
	})
}

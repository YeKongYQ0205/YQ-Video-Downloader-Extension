package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func TestHTTPStatusIndependentOfEpisodeNumber(t *testing.T) {
	for _, id := range []string{"ep24031", "ep14040", "ep14019", "https://example.test/403.mp4?code=404"} {
		_, err := downloadFailure("ERROR: [generic] "+id+": HTTP Error 503: Service Unavailable", "重试")
		if !errors.Is(err, errRouteNetwork) {
			t.Errorf("作品号影响了 503 换线 %s", id)
		}
	}
	for _, status := range []string{"HTTP Error 403: Forbidden", "HTTP/1.1 401 Unauthorized", "HTTP 404 Not Found"} {
		msg, err := downloadFailure("connection error: "+status, "重试")
		if err != nil || msg == "重试" {
			t.Errorf("访问限制不应换线或自动重试 %s", status)
		}
	}
}

// 下载时新出现同尺寸增强档，菜单可折叠，但原选择的轨道和容量检查都应保留。
func TestBiliRefreshEstimateForHiddenVariant(t *testing.T) {
	r := sampleBili(t)
	original := r.Info.Dash.Video
	r.Info.Dash.Video = original[:1]
	ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return r })
	row := biliResolve(ctx, videoTarget{url: ep34489}, "best", false).item
	c := videoCatalog{id: "c", rows: []candidate{{target: videoTarget{url: ep34489}, item: row}}}
	b, ok := c.selection(request{ID: "c", Selected: []int{1}, Formats: map[int]int{1: 1}})
	if !ok || b.Estimates[0].Bytes != 106000000 {
		t.Fatal("初始选项")
	}
	r.Info.Dash.Video = original
	r.Info.Dash.Video[0].Size += 4096
	routes, msg := biliDownloads(ctx, locations{}, b, 0)
	if msg != "" || len(routes) == 0 || routes[0].estimate.Bytes != 106004096 || !routes[0].estimate.Merge {
		t.Fatal("未复查原轨道最新体积", msg)
	}
}

// 音轨换线时，同名半成品、格式不符或来源不明的文件都不能带到下一条线路。
func TestBiliReuseOnlyMatchingVideo(t *testing.T) {
	p, b := parallelFixture(t)
	p.bin = os.Getenv("VB_BIN")
	video := fixtureMP4(t, 8192, "red")
	if p.prepareParts(b.ID) != nil {
		t.Fatal("prepare")
	}
	for _, tc := range []struct {
		mode           string
		size, duration int64
		codec          string
		want           int64
	}{
		{"verified", 8192, 2000, "MPEG-4", 8192}, {"duration-only", 0, 2000, "MPEG-4", 8192},
		{"partial", 8192, 2000, "MPEG-4", 0}, {"wrong-size", 9000, 2000, "MPEG-4", 0},
		{"wrong-codec", 8192, 2000, "H.265", 0}, {"wrong-duration", 0, 20000, "MPEG-4", 0},
		{"unknown", 0, 0, "MPEG-4", 0}, {"other-task", 8192, 2000, "MPEG-4", 0},
	} {
		base := filepath.Join(p.parts(b.ID), "01", tc.mode)
		if tc.mode == "other-task" {
			base = t.TempDir()
		}
		from, to := filepath.Join(base, "from"), filepath.Join(base, "to")
		name := "编号.fb80-7.mp4"
		if tc.mode == "partial" {
			name += ".part"
		}
		if os.MkdirAll(from, 0700) != nil || os.WriteFile(filepath.Join(from, name), video, 0600) != nil {
			t.Fatal("prepare track")
		}
		v := biliRetryVideo{id: "b80-7", codec: tc.codec, width: 320, height: 180, size: tc.size, duration: tc.duration}
		n := v.reuse(t.Context(), p, b, from, to)
		if n != tc.want {
			t.Errorf("%s reused %d", tc.mode, n)
		}
		where := from
		if tc.want != 0 {
			where = to
		}
		if got, err := os.ReadFile(filepath.Join(where, name)); err != nil || !bytes.Equal(got, video) {
			t.Error(tc.mode, "track moved unexpectedly or changed")
		}
	}
}

// 每次只交付一个音视频组合，交叉验证两条轨道分别只有一个可用节点的情况。
func TestBiliBackupTracks(t *testing.T) {
	r := sampleBili(t)
	primary := r.Info.Dash.Video[1].URL
	r.Info.Dash.Video[1].Backup = []string{"http://a.bilivideo.com/no", "https://a.bilivideo.com.invalid/invalid", primary, "https://v.bilivideo.cn/plus.m4s?key=one", "https://v.bilivideo.cn/plus.m4s?key=one", "https://v2.bilivideo.com/plus.m4s", "https://unused.bilivideo.com/x"}
	r.Info.Dash.Audio[0].Backup = []string{"https://a.bilivideo.cn/a.m4s", "https://a.bilivideo.cn:8443/a.m4s"}
	calls := 0
	ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { calls++; return r })
	b := newTask([]string{ep34489})
	routes, msg := biliDownloads(ctx, locations{}, b, 0)
	if msg != "" || calls != 1 || len(routes) != 6 {
		t.Fatal("bounded combinations", msg, calls, len(routes))
	}
	seen := map[string]bool{}
	for i, c := range routes {
		var desc struct{ Formats []biliFormat }
		if err := json.Unmarshal(c.payload, &desc); err != nil || len(desc.Formats) != 2 {
			t.Fatal("invalid payload", i)
		}
		v, a := desc.Formats[0], desc.Formats[1]
		if v.ID != "b112-7" || a.ID != "a30280" || !slices.Contains([]string{primary, r.Info.Dash.Video[1].Backup[3], r.Info.Dash.Video[1].Backup[5]}, v.URL) || !slices.Contains([]string{r.Info.Dash.Audio[0].URL, r.Info.Dash.Audio[0].Backup[0]}, a.URL) || (i == 0 && v.URL != primary) {
			t.Fatal("changed track or untrusted URL", i)
		}
		if strings.Contains(strings.Join(c.args, " "), "bilivideo") || strings.Contains(strings.Join(c.args, " "), "key=") || bytes.Contains(c.payload, []byte("backup")) {
			t.Fatal("leaked backup URLs")
		}
		seen[v.URL+" "+a.URL] = true
	}
	if len(seen) != 6 {
		t.Fatal("duplicates")
	}
	for _, s := range []string{"HTTP Error 403: Forbidden", "HTTP Error 401", "HTTP Error 404: Not Found", "permission denied", "No space left on device", "DRM", "unknown"} {
		_, err := downloadFailure(s, "failed")
		n := 0
		runRoutes(ctx, routes, &view{}, func(view) {}, func(downloadCommand) error { n++; return errors.Join(errors.New("process failed"), err) })
		if n != 1 {
			t.Errorf("%s: retried %d", s, n)
		}
	}
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	n := 0
	_, retry := downloadFailure("HTTP Error 503: Service Unavailable", "failed")
	err := runRoutes(stop, routes, &view{}, func(view) {}, func(downloadCommand) error { n++; cancel(); return retry })
	if n != 1 || !errors.Is(err, context.Canceled) {
		t.Fatal("did not stop on cancellation", n, err)
	}
}

// 即使接收端用本地代码页读取标准输入，JSON 还原后的标题、特殊字符和临时地址也必须保持原值。
func TestBiliDownloadUnicode(t *testing.T) {
	r := sampleBili(t)
	r.Title = `第1话 "春天" Café 東京 𠮷🌸 \u4e2d & <完>`
	track := &r.Info.Dash.Video[1]
	track.URL = "https://a.bilivideo.com/视频.m4s?name=原片&tag=%E7%94%B2"
	track.Backup = []string{"https://b.bilivideo.cn/视频.m4s?name=备用"}
	ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return r })
	routes, msg := biliDownloads(ctx, locations{}, newTask([]string{ep34489}), 0)
	if msg != "" || len(routes) != 2 {
		t.Fatal("未生成主备线路", msg)
	}
	wantURLs := []string{track.URL, track.Backup[0]}
	for i, c := range routes {
		if bytes.ContainsFunc(c.payload, func(r rune) bool { return r > 127 }) {
			t.Errorf("线路 %d 的 JSON 仍依赖接收端代码页", i)
		}
		var info struct {
			Title   string
			Formats []biliFormat
		}
		if err := json.Unmarshal(c.payload, &info); err != nil || info.Title != r.Title || len(info.Formats) != 2 ||
			info.Formats[0].URL != wantURLs[i] {
			t.Errorf("线路 %d 的标题或播放地址发生变化", i)
		}
	}
}

// 仅在测试进程中把已核验的地址改成本机服务。实际启动随包下载器，核对 503 后备线接手的标题、文件名和成品字节。
func TestBiliBackupTransfer(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN for local Bili route test")
	}
	t.Setenv("NO_PROXY", "*")
	var first, second atomic.Int32
	content := string(fixtureMP4(t, 7*8192, "blue"))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/primary.mp4" {
			first.Add(1)
			http.Error(w, "unavailable", 503)
			return
		}
		if r.URL.Path != "/backup.mp4" {
			http.NotFound(w, r)
			return
		}
		second.Add(1)
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "clip.mp4", time.Time{}, strings.NewReader(content))
	}))
	defer s.Close()
	p, _ := parallelFixture(t)
	p.bin = bin
	b := newTask([]string{ep34489})
	b.Expanded, b.Selection = true, []int{0}
	switched := 0
	var displayTitle string
	ev := runBatchTest(t, p, b, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		info := biliInfo{Duration: 2000, Quality: 80, Durl: []biliDirect{{URL: "https://a.bilivideo.com/primary.mp4", Backup: []string{"https://b.bilivideo.cn/backup.mp4"}, Size: int64(len(content))}}}
		ctx = usingBili(ctx, func(context.Context, biliQuery) biliResult {
			return biliResult{Title: "线路测试 𠮷🌸", Access: "login", Info: info}
		})
		routes, msg := biliDownloads(ctx, p, b, i)
		if msg != "" || len(routes) != 2 {
			v.Message = "invalid routes"
			return errors.New(v.Message)
		}
		return runRoutes(ctx, routes, v, func(u view) {
			if strings.Contains(u.Message, "备用线路") {
				switched++
			}
			report(u)
		}, func(c downloadCommand) error {
			c.payload = bytes.ReplaceAll(c.payload, []byte("https://a.bilivideo.com"), []byte(s.URL))
			c.payload = bytes.ReplaceAll(c.payload, []byte("https://b.bilivideo.cn"), []byte(s.URL))
			return runDownloadCommand(ctx, p, b, i, v, func(u view) {
				if u.Status == "downloading" {
					displayTitle = u.Title
				}
				report(u)
			}, c)
		})
	})
	files, _ := filepath.Glob(filepath.Join(p.out(b), "*.mp4"))
	if !ev.ok || first.Load() != 1 || second.Load() != 1 || switched != 1 || len(files) != 1 {
		t.Fatal("switch", ev.ok, ev.state.Message, first.Load(), second.Load(), switched, len(files))
	}
	if displayTitle != "线路测试 𠮷🌸" || filepath.Base(files[0]) != "线路测试 𠮷🌸.mp4" {
		t.Errorf("下载卡片标题 %q，默认文件名 %q", displayTitle, filepath.Base(files[0]))
	}
	got, err := os.ReadFile(files[0])
	if err != nil || string(got) != content {
		t.Fatal("wrong contents", err)
	}
}

// 音轨在视频传完后失败。必须使用同一格式的备用音轨，合并后的文件仍应有完整的音视频和时长。
func TestBiliDASHBackupTransfer(t *testing.T) {
	t.Run("custom", func(t *testing.T) { checkBiliDASHBackupTransfer(t, false) })
	t.Run("resume-legacy-title", func(t *testing.T) { checkBiliDASHBackupTransfer(t, true) })
}

func checkBiliDASHBackupTransfer(t *testing.T, resume bool) {
	p, _ := parallelFixture(t)
	p.bin = os.Getenv("VB_BIN")
	if p.bin == "" {
		t.Skip("set VB_BIN for DASH backup test")
	}
	t.Setenv("NO_PROXY", "*")
	dir := t.TempDir()
	media := func(name, input, codec string) []byte {
		dst := filepath.Join(dir, name)
		cmd := dyTool(t.Context(), p, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", input, "-c", codec, dst)
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	video := media("clip.mp4", "testsrc2=size=320x180:rate=12:duration=2", "mpeg4")
	audio := media("clip.m4a", "sine=frequency=440:duration=2", "aac")
	var primary, backup, videoRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v.m4s":
			if r.Method == http.MethodGet {
				videoRequests.Add(1)
				if resume && !strings.HasPrefix(r.Header.Get("Range"), "bytes=8192-") {
					t.Errorf("未从旧分片续传，Range = %q", r.Header.Get("Range"))
				}
			}
			http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(video))
		case "/a.m4s":
			primary.Add(1)
			http.Error(w, "interrupted", 502)
		case "/second.m4s":
			backup.Add(1)
			http.ServeContent(w, r, "clip.m4a", time.Time{}, bytes.NewReader(audio))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	info := biliInfo{Duration: 2000, Quality: 80}
	info.Dash.Video = []biliTrack{{ID: 80, Width: 320, Height: 180, Codecid: 7, Codecs: "mp4v", Size: int64(len(video)), URL: "https://a.bilivideo.com/v.m4s"}}
	info.Dash.Audio = []biliTrack{{ID: 30280, Codecs: "mp4a.40.2", Size: int64(len(audio)), URL: "https://a.bilivideo.com/a.m4s", Backup: []string{"https://b.bilivideo.cn/second.m4s"}}}
	naming, name := "{剧名} {集号} [{画质} {编码}]", "星河 15 [180P MPEG-4].mp4"
	if resume {
		naming, name = "", "1 线路测试.mp4"
	}
	c := videoCatalog{id: "dash", rows: []candidate{{target: videoTarget{url: ep34489}, item: itemView{Series: "星河", Episode: "15", Title: "1 线路测试"}}}}
	b, ok := c.selection(request{ID: c.id, Selected: []int{1}, Naming: naming})
	if !ok {
		t.Fatal("selection")
	}
	b.Concurrency = 1
	var displayTitle string
	ev := runBatchTest(t, p, b, func(ctx context.Context, p locations, b task, i int, v *view, report func(view)) error {
		ctx = usingBili(ctx, func(context.Context, biliQuery) biliResult {
			return biliResult{Title: "1 线路测试", Access: "login", Info: info}
		})
		routes, msg := biliDownloads(ctx, p, b, i)
		if msg != "" || len(routes) != 2 {
			v.Message = "invalid routes"
			return errors.New(v.Message)
		}
		if resume {
			// 模拟旧版在简体中文 Windows 上暂停时留下的同一线路、同一格式分片。
			dir := routes[0].tempDir()
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "1 绾胯矾娴嬭瘯.fb80-7.mp4.part"), video[:8192], 0600); err != nil {
				return err
			}
		}
		return runRoutes(ctx, routes, v, report, func(c downloadCommand) error {
			c.payload = bytes.ReplaceAll(c.payload, []byte("https://a.bilivideo.com"), []byte(server.URL))
			c.payload = bytes.ReplaceAll(c.payload, []byte("https://b.bilivideo.cn"), []byte(server.URL))
			err := runDownloadCommand(ctx, p, b, i, v, report, c)
			displayTitle = v.Title
			return err
		})
	})
	if !ev.ok || primary.Load() != 1 || backup.Load() != 1 {
		t.Fatal("unexpected DASH result", ev.ok, ev.state.Message, primary.Load(), backup.Load())
	}
	if videoRequests.Load() != 1 {
		t.Errorf("音频换线重复下载视频 %d 次请求", videoRequests.Load())
	}
	if displayTitle != "1 线路测试" {
		t.Errorf("分轨下载标题发生变化 %q", displayTitle)
	}
	out := filepath.Join(p.out(b), name)
	want := douyinPlan{track: douyinTrack{Width: 320, Height: 180, Split: true}, duration: 2000}
	if p.verifiedCount(b, 0) != 1 || !dyProbe(t.Context(), p, want, out) {
		t.Fatal("missing audio, mismatched dimensions or incomplete mux")
	}
}

// 仅匹配当前批次、线路和格式。已存在的正确文件、其他分片以及没有可靠长度的记录都要保留。
func TestBiliLegacyPartIsolation(t *testing.T) {
	for _, mode := range []string{"match", "conflict", "wrong-track", "unknown-size", "too-large", "other-route", "custom", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			p, b := parallelFixture(t)
			b.URLs[1] = ep34489
			b.Selection = make([]int, len(b.URLs))
			b.Estimates = make([]sizeEstimate, len(b.URLs))
			if mode == "custom" {
				b.Naming = "{标题}"
			}
			r := sampleBili(t)
			r.Title = "线路测试"
			if mode == "unknown-size" {
				r.Info.Dash.Video[1].Size = 0
			} else if mode == "too-large" {
				r.Info.Dash.Video[1].Size = 2
			}
			ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return r })
			cmds, msg := biliDownloads(ctx, p, b, 1)
			if msg != "" || len(cmds) != 1 || p.prepareParts(b.ID) != nil {
				t.Fatal("setup", msg)
			}
			dir := cmds[0].tempDir()
			oldDir, suffix := dir, ".fb112-7.mp4.part"
			if mode == "other-route" {
				oldDir = filepath.Join(filepath.Dir(dir), "b-1111111111111111")
			} else if mode == "wrong-track" {
				suffix = ".fb80-7.mp4.part"
			}
			src := filepath.Join(oldDir, "02 - 绾胯矾娴嬭瘯"+suffix)
			dst := filepath.Join(dir, "02 - 线路测试.fb112-7.mp4.part")
			if os.MkdirAll(oldDir, 0700) != nil || os.WriteFile(src, []byte("old"), 0600) != nil {
				t.Fatal("create partial")
			}
			if mode == "conflict" && os.WriteFile(dst, []byte("new"), 0600) != nil {
				t.Fatal("create conflict")
			}
			if mode == "cancelled" {
				stop, cancel := context.WithCancel(ctx)
				cancel()
				ctx = stop
			}
			cmds[0].resumeBiliParts(ctx, p, b, dir)
			if mode == "match" {
				if _, err := os.Lstat(src); !os.IsNotExist(err) {
					t.Fatal("分片未移交")
				}
				src = dst
			} else if mode == "conflict" {
				if data, err := os.ReadFile(dst); err != nil || string(data) != "new" {
					t.Fatal("已有分片被覆盖")
				}
			} else if _, err := os.Lstat(dst); !os.IsNotExist(err) {
				t.Fatal("错误复用分片")
			}
			if data, err := os.ReadFile(src); err != nil || string(data) != "old" {
				t.Fatal("丢失分片")
			}
		})
	}
}

func TestBiliPublicCamelCaseBackups(t *testing.T) {
	var info biliInfo
	if err := json.Unmarshal([]byte(`{"quality":80,"dash":{"video":[{"id":80,"width":1920,"height":1080,"codecs":"h264","codecid":7,"baseUrl":"https://a.bilivideo.com/v.m4s","backupUrl":["https://b.bilivideo.com/v.m4s"]}],"audio":[{"id":30280,"codecs":"aac","base_url":"https://a.bilivideo.com/a.m4s","backupUrl":["https://b.bilivideo.com/a.m4s"]}]}}`), &info); err != nil {
		t.Fatal(err)
	}
	ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return biliResult{Access: "guest", Info: info} })
	routes, msg := biliDownloads(ctx, locations{}, newTask([]string{ep34489}), 0)
	if msg != "" || len(routes) != 4 {
		t.Fatal("camelCase aliases missing", msg, len(routes))
	}
	dirs := map[string]bool{}
	for _, route := range routes {
		for _, arg := range route.args {
			if strings.HasPrefix(arg, "temp:") {
				dirs[arg] = true
			}
		}
	}
	if len(dirs) != 4 {
		t.Fatal("shared partial directories for distinct endpoints")
	}
}

func TestBiliSpaceAfterRefresh(t *testing.T) {
	p, _ := parallelFixture(t)
	p.bin = t.TempDir() // 禁止启动真实下载器。体积要在取回播放元数据后、发起传输前重新核对。
	b := newTask([]string{ep34489})
	b.Expanded, b.Selection = true, []int{0}
	if err := p.prepareParts(b.ID); err != nil {
		t.Fatal(err)
	}
	info := biliInfo{Duration: 120000, Quality: 80, Durl: []biliDirect{{URL: "https://a.bilivideo.com/v.mp4", Size: 8e15}}}
	ctx := usingBili(t.Context(), func(context.Context, biliQuery) biliResult { return biliResult{Access: "guest", Info: info} })
	v := view{}
	err := attempt(ctx, p, b, 0, &v, func(view) {})
	if err == nil || !strings.Contains(v.Message, "空间不足") || errors.Is(err, errDownloaderStart) {
		t.Fatal("unresolved track started without capacity", v.Message)
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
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

// 单条选择的开销不能随整张目录增长。未选行包含无效的画质时，必须隔离并拒绝越界选择。
func TestSparseSelectionAndOrdering(t *testing.T) {
	c := videoCatalog{id: "sparse", rows: make([]candidate, maxExpandedLinks)}
	c.rows[0] = candidate{target: videoTarget{url: "https://example.test/first.mp4"}, item: itemView{Options: []formatOption{{selector: "first"}}}}
	c.rows[999] = candidate{target: videoTarget{url: "https://example.test/last.mp4"}, item: itemView{Options: []formatOption{{selector: "last"}}}}
	req := request{ID: c.id, Selected: []int{1000, 1}, Formats: map[int]int{1000: 1, 1: 1}}
	b, ok := c.selection(req)
	if !ok || !slices.Equal(b.FormatIDs, []string{"first", "last"}) || !slices.Equal(req.Selected, []int{1000, 1}) {
		t.Fatal("unordered selection changed the data or the request")
	}
	for _, invalid := range []map[int]int{{1000: 0}, {1: 2}, {2: 1}, {999: 1, 1: 1}} {
		req.Formats = invalid
		if _, ok := c.selection(req); ok {
			t.Fatal("unselected or invalid format accepted", invalid)
		}
	}
	c.rows[0].item.Options[0].selector = ""
	req.Formats = map[int]int{1: 1}
	if _, ok := c.selection(req); ok {
		t.Fatal("explicit empty format silently became automatic")
	}
}

// 输入中只有可选的预览信息损坏时，仍保留有效条目和时长回退。
func TestMetadataPreviewFallback(t *testing.T) {
	src := videoTarget{url: "https://example.test/watch?v=1"}
	raw := `{"title":"第一集","duration":123,"duration_string":123,"ext":"mp4","url":"https://example.test/temp.mp4?test=short"}`
	row, media, ok := metadataRow(raw, src, true)
	if !ok || row.item.Title != "第一集" || row.item.Format != "" || row.item.Duration != "02:03" || row.target != src || media != "https://example.test/temp.mp4?test=short" {
		t.Fatal("invalid optional preview dropped the video or captured a temporary link", row)
	}
}

// 从多组检索结果构建目录，核对去重顺序、画质回填和选择编号在任务恢复后的对应关系。
func TestCatalogPreviewAndSelection(t *testing.T) {
	const source = "https://host.test/videos?page=4"
	first, _, ok := metadataRow("{\"url\":\"https://host.test/watch?v=3\",\"_type\":\"url\",\"title\":\"红叶\",\"playlist_index\":1,\"duration\":125}\t\"https://img.test/poster.jpg\"", videoTarget{url: source}, true)
	if !ok || first.item.Duration != "02:05" || first.item.Thumbnail != "https://img.test/poster.jpg" || first.target.url != "https://host.test/watch?v=3" || first.target.index != 0 {
		t.Fatal(first)
	}
	second, _, ok := metadataRow("{\"title\":\"街景\",\"playlist_index\":2,\"webpage_url\":\""+source+"\",\"url\":\"https://cdn.test/out.mp4?expires=123\"}", videoTarget{url: source}, true)
	if !ok || second.target.index != 2 || second.target.url != source {
		t.Fatal(second)
	}
	third, _, ok := metadataRow("{\"title\":\"海岸\",\"url\":\"https://cdn.test/clip.mp4\",\"ext\":\"mp4\",\"filesize\":900}", videoTarget{url: "https://host.test/three"}, true)
	if !ok || third.item.Size != 900 {
		t.Fatal(third)
	}
	c := videoCatalog{id: "one", phase: "searching", total: 2, groups: make([]inspection, 2)}
	send := func(v view) {}
	c.receive(inspectionUpdate{1, inspection{rows: []candidate{first, third}}}, send)
	c.receive(inspectionUpdate{0, inspection{rows: []candidate{first, second}}}, send)
	if len(c.rows) != 3 || c.rows[1].item.Link != 2 || c.rows[1].item.Title != "街景" || c.phase != "results" {
		t.Fatalf("unstable ordering or deduplication: %+v", c.rows)
	}
	for _, req := range []request{{ID: "one"}, {ID: "other", Selected: []int{1}}, {ID: "one", Selected: []int{1, 1}}, {ID: "one", Selected: []int{-1}}, {ID: "one", Selected: []int{4}}} {
		if _, ok := c.selection(req); ok {
			t.Error("invalid selection accepted", req)
		}
	}
	c.completed, c.phase, c.quality = 0, "resolving", "720"
	resolved, _, ok := metadataRow("{\"title\":\"街景\",\"playlist_index\":2,\"height\":720,\"duration_string\":\"1:10\",\"filesize_approx\":200000,\"protocol\":\"m3u8_native\"}", second.target, false)
	if !ok {
		t.Fatal("indexed entry not resolved")
	}
	c.receive(inspectionUpdate{1, inspection{rows: []candidate{resolved}}}, send)
	c.receive(inspectionUpdate{0, inspection{warning: resolveWarning}}, send)
	c.receive(inspectionUpdate{2, inspection{rows: []candidate{third}}}, send)
	if c.phase != "resolved" || c.rows[0].item.Status != "error" || c.rows[1].item.Height != 720 || c.rows[1].item.Format != "M3U8" || !c.rows[1].item.Estimated {
		t.Fatal("resolution lost a field or updated the wrong row")
	}
	selected, ok := c.selection(request{ID: "one", Selected: []int{3, 2}})
	if !ok || !selected.Expanded || !slices.Equal(selected.URLs, []string{source, third.target.url}) || !slices.Equal(selected.Selection, []int{2, 0}) {
		t.Fatal("selected queue changed", selected)
	}
	p, _ := parallelFixture(t)
	if os.MkdirAll(p.work, 0700) != nil || p.save(selected) != nil {
		t.Fatal("save failed")
	}
	recovered, err := p.load()
	if err != nil || !slices.Equal(recovered.Selection, selected.Selection) {
		t.Fatal("lost selection across resume", err)
	}
	if args := strings.Join(downloadArgs(p, recovered, 0), " "); !strings.Contains(args, "--yes-playlist --playlist-items 2") {
		t.Error("playlist not restricted to selected index")
	}
	if args := strings.Join(downloadArgs(p, recovered, 1), " "); !strings.Contains(args, "--no-playlist --playlist-items 1") {
		t.Error("single video could expand again")
	}
	recovered.Selection = []int{-2, 1}
	if recovered.validSelection() {
		t.Error("bad checkpoint accepted")
	}
}

// 构造超长目录，检查分块大小与截断警告。展开后的结果数可以超过原始链接输入上限。
func TestCatalogLargeBatch(t *testing.T) {
	c := videoCatalog{id: "many", phase: "searching", total: 1, groups: make([]inspection, 1)}
	var rows []candidate
	for i := range maxExpandedLinks + 1 {
		rows = append(rows, candidate{videoTarget{url: fmt.Sprintf("https://host.test/video/%d", i)}, itemView{Title: strings.Repeat("文", 120), Thumbnail: "https://host.test/img?" + strings.Repeat("&", 2010)}})
	}
	count := 0
	c.receive(inspectionUpdate{0, inspection{rows: rows}}, func(v view) {
		data, _ := json.Marshal(v)
		if len(data) > maxFrame {
			t.Fatal("oversized frame", len(data))
		}
		count += len(v.Items)
	})
	if count != maxExpandedLinks || c.warning != limitWarning {
		t.Fatalf("unreported truncation, %d rows, %s", count, c.warning)
	}
	selected := make([]int, count)
	for i := range selected {
		selected[i] = i + 1
	}
	if b, ok := c.selection(request{ID: c.id, Selected: selected}); !ok || len(b.URLs) != count {
		t.Fatal("expanded list restricted to 50")
	}
}

// 使用本机测试服务器和随包工具走通检索、解析与下载。检索时不能启动媒体传输，最后只保存勾选项。
func TestCatalogLocalDownloadOnlySelected(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN to test local search, resolution and selected download")
	}
	t.Setenv("NO_PROXY", "*")
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	p, _ := parallelFixture(t)
	p.bin = bin
	var first, second atomic.Int32
	clip := string(fixtureMP4(t, 40960, "blue"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/list?page=4":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<html><head><title>景色</title></head><body><video controls src='/first.mp4?part=1'></video><video controls src='/second.mp4?part=2'></video></body></html>")
		case "/first.mp4?part=1", "/second.mp4?part=2":
			w.Header().Set("Content-Type", "video/mp4")
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", "40960")
				return
			}
			if r.URL.Path == "/first.mp4" {
				first.Add(1)
			} else {
				second.Add(1)
			}
			http.ServeContent(w, r, "clip.mp4", time.Time{}, strings.NewReader(clip))
		default:
			t.Errorf("unexpected path %s", r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	var c videoCatalog
	defer c.close()
	send := func(v view) {}
	run := func(req request) {
		t.Helper()
		if !c.handle(ctx, p, req, send, func(msg string) { t.Fatal(msg) }) {
			t.Fatal("unhandled", req.Action)
		}
		for c.updates != nil {
			select {
			case u := <-c.updates:
				c.receive(u, send)
			case <-ctx.Done():
				t.Fatal("inspection timed out")
			}
		}
	}
	run(request{Action: "search", URLs: []string{server.URL + "/list?page=4"}, Concurrency: 1})
	if len(c.rows) != 2 || c.rows[1].target.index != 2 {
		t.Fatalf("expected two indexed videos: %+v / %s", c.rows, c.warning)
	}
	run(request{Action: "resolve", ID: c.id, Concurrency: 2, Quality: "720"})
	for _, row := range c.rows {
		if row.item.Status != "resolved" || row.item.Title == "" || row.item.Format != "MP4" || row.item.Size != 40960 {
			t.Errorf("metadata missing: %+v", row)
		}
	}
	for _, dir := range []string{p.root, p.work} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Error("inspection created a directory")
		}
	}
	if first.Load() != 0 || second.Load() != 0 {
		t.Fatal("inspection transferred media")
	}
	b, ok := c.selection(request{ID: c.id, Selected: []int{2}})
	if !ok {
		t.Fatal("cannot choose second video")
	}
	b.Concurrency, b.Quality = 2, "720"
	events := make(chan event, 16)
	go prepareBatch(ctx, p, b, events)
	for {
		select {
		case e := <-events:
			if e.end == nil {
				continue
			}
			saved, _ := filepath.Glob(filepath.Join(p.out(b), "*.mp4"))
			if !e.ok || len(saved) != 1 || first.Load() != 0 || second.Load() < 1 {
				t.Fatalf("incorrect selection %+v, files=%d requests=%d/%d", e.state, len(saved), first.Load(), second.Load())
			}
			return
		case <-ctx.Done():
			t.Fatal("selected download timed out")
		}
	}
}

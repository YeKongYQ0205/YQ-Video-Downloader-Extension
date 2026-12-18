package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 使用随包的原始工具。每轮都读取完整文件并核对摘要，测量不含下载或网络延迟。
func BenchmarkVerifyTools(b *testing.B) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		b.Skip("set VB_BIN for native tool verification")
	}
	for b.Loop() {
		if err := verifyTools(bin); err != nil {
			b.Fatal(err)
		}
	}
}

// 测量运行中的调度器。启动、收尾和本地文件检查放在计时区间外。
func BenchmarkQueueProgress(b *testing.B) {
	for _, test := range []struct {
		name    string
		paused  bool
		workers int
	}{{"pending", false, 1}, {"paused", true, 1}, {"paused_default", true, 5}} {
		b.Run(test.name, func(b *testing.B) {
			dir := b.TempDir()
			p := locations{root: filepath.Join(dir, "Downloads"), work: filepath.Join(dir, "YQ", stateDirectory, "active")}
			t := newTask(make([]string, maxExpandedLinks))
			t.Expanded, t.Concurrency = true, test.workers
			t.Selection, t.Paused = make([]int, len(t.URLs)), make([]bool, len(t.URLs))
			for i := range t.URLs {
				t.URLs[i], t.Paused[i] = "https://example.test/"+strconv.Itoa(i)+".mp4", test.paused && i > 0
			}
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			events := make(chan event, 1)
			go runDownloads(ctx, p, t, events, func(ctx context.Context, _ locations, _ task, _ int, v *view, report func(view)) error {
				v.Status = "downloading"
				for ctx.Err() == nil {
					v.Bytes++
					report(*v)
				}
				return ctx.Err()
			})
			if first := <-events; first.end != nil || first.state.Waiting != maxExpandedLinks-1 {
				b.Fatal("queue did not start", first.state.Message)
			}
			for b.Loop() {
				ev := <-events
				if ev.end != nil || ev.state.forPage(1).Items[0].Bytes == 0 {
					b.Fatal("missing progress")
				}
			}
			cancel()
			for (<-events).end == nil {
			}
		})
	}
}

// 模拟成品已保存、完成标记尚未写入时的恢复。若发生实际传输则测试失败。
func BenchmarkResumeReceipt(b *testing.B) {
	dir := b.TempDir()
	p := locations{root: filepath.Join(dir, "Downloads"), work: filepath.Join(dir, "YQ", stateDirectory, "active")}
	t := newTask([]string{"https://example.test/demo.mp4"})
	t.Expanded, t.Selection = true, []int{0}
	if p.prepareParts(t.ID) != nil || os.MkdirAll(p.out(t), 0700) != nil || fakeSave(p, t, 0) != nil {
		b.Fatal("fixture")
	}
	updates := make(chan linkUpdate, 1)
	fetch := func(context.Context, locations, task, int, *view, func(view)) error {
		b.Fatal("duplicate transfer")
		return nil
	}
	for b.Loop() {
		runInput(b.Context(), p, t, view{Link: 1}, fetch, updates)
		if result := <-updates; !result.done || !result.ok || result.state.Completed != 1 {
			b.Fatal("restore failed")
		}
	}
}

func BenchmarkListMetadata(b *testing.B) {
	source := videoTarget{url: "https://example.test/list?page=2&series=1"}
	line := `{"_type":"url","webpage_url":"https://example.test/watch?v=7","title":"第七集：相遇","playlist_index":7,"playlist_count":1000,"thumbnail":"https://cover.example.test/7.jpg","duration_string":"21:08","duration":1268,"protocol":"https","ext":"mp4"}`
	for b.Loop() {
		row, _, ok := metadataRow(line, source, true)
		if !ok || row.item.Duration != "21:08" || row.item.Title != "第七集：相遇" {
			b.Fatal("lost metadata")
		}
	}
}

func BenchmarkPageLinks(b *testing.B) {
	page, _ := url.Parse("https://example.test/list?page=2&series=1")
	var html strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&html, `<a href="/about/%d">简介</a><a href="/watch?v=%d">第 %d 集</a>`, i, i, i)
	}
	for b.Loop() {
		if got := readPageLinks(strings.NewReader(html.String()), page); len(got.rows) != 1000 || got.warning != "" {
			b.Fatal("missing page links", len(got.rows), got.warning)
		}
	}
}

func BenchmarkBatchSelection(b *testing.B) {
	c := videoCatalog{id: "test", rows: make([]candidate, maxExpandedLinks)}
	r := request{ID: c.id}
	for i := range c.rows {
		c.rows[i] = candidate{target: videoTarget{url: "https://example.test/" + strconv.Itoa(i)},
			item: itemView{Link: i + 1, Series: strings.Repeat("系列", 55), Title: strings.Repeat("演示标题", 28), Height: 1080, Codec: "avc1"}}
		r.Selected = append(r.Selected, i+1)
	}
	for _, named := range []bool{false, true} {
		b.Run(fmt.Sprintf("named=%t", named), func(b *testing.B) {
			r := r
			if named {
				r.Naming = "{剧名} - {标题} - 第{集号}集 [{画质} {编码}]"
			}
			for b.Loop() {
				batch, ok := c.selection(r)
				if !ok || len(batch.URLs) != maxExpandedLinks {
					b.Fatal("incomplete selection")
				}
			}
		})
	}
}

// 有记录但不匹配的选项不应触发逐文件访问。每次预览仍重新读取历史文件。
func BenchmarkHistoryPreview(b *testing.B) {
	dir := b.TempDir()
	p := locations{root: filepath.Join(dir, "Downloads"), work: filepath.Join(dir, "YQ", stateDirectory, "active")}
	h := p.history(profileA, false)
	if err := os.MkdirAll(p.work, 0700); err != nil {
		b.Fatal(err)
	}
	t := newTask(make([]string, maxExpandedLinks))
	t.Selection = make([]int, len(t.URLs))
	var selected []int
	for i := range t.URLs {
		t.URLs[i] = "https://example.test/new/" + strconv.Itoa(i)
		selected = append(selected, i+1)
	}
	for _, count := range []int{0, maxHistory} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			if count > 0 {
				rows := make([]historyEntry, count)
				for i := range rows {
					rows[i] = historyEntry{historyKey("https://example.test/old/"+strconv.Itoa(i), 0, 0), p.root, t.ID, savedOutput{"demo.mp4", 123, 45}}
				}
				if err := saveJSON(h.path, rows); err != nil {
					b.Fatal(err)
				}
			}
			for b.Loop() {
				if hits, err := h.previewDuplicates(t, selected); err != nil || len(hits) != 0 {
					b.Fatal("unexpected match", hits, err)
				}
			}
		})
	}
}

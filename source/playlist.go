package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// URL 路径只决定是否值得探测列表，不能据此断定页面一定有多条视频。
var listPath = regexp.MustCompile(`(?i)/(?:@[^/]+|channels?|users?|model|pornstar|playlists?|lists?|collections?|albums?|videos|feed|search|series|sets)(?:/|$)`)

// videoFile 标记可通过普通文件响应获取大小的视频。
// 播放清单、分片和音频也可能是媒体直链，由 mediaLink 另行识别。
func videoFile(ext string) bool {
	switch ext {
	case ".mp4", ".m4v", ".webm", ".mkv", ".mov", ".flv", ".avi", ".mpg", ".mpeg", ".wmv", ".3gp", ".ogv":
		return true
	}
	return false
}

// mediaLink 根据 URL 路径末尾的扩展名识别直链，避免把媒体当作需要展开的页面。
func mediaLink(u *url.URL) bool {
	ext := strings.ToLower(path.Ext(u.Path))
	return savedMedia(ext) || ext == ".m3u8" || ext == ".mpd"
}

// mayBePlaylist 控制旧任务的列表探测范围，直接媒体地址不再交给列表提取器。
func mayBePlaylist(raw string, single bool) bool {
	u, err := url.Parse(raw)
	if err != nil || mediaLink(u) {
		return false
	}
	// 单条未知页面允许预检。多条输入只探测带有列表特征的链接，减少重复请求。
	q := u.Query()
	return single || q.Has("list") || q.Has("page") || q.Has("playlist") || listPath.MatchString(u.Path)
}

// flatEntry 描述通用提取器返回的浅层列表项。Index 是原页编号，Count 和 Size 用于核对完整性。
type flatEntry struct {
	Type   string `json:"_type"`
	URL    string `json:"url"`
	Page   string `json:"webpage_url"`
	Parent string `json:"playlist_webpage_url"`
	Index  int    `json:"playlist_index"`
	Count  int    `json:"playlist_count"`
	Size   int    `json:"n_entries"`
}

// pageKey 统一查询参数顺序，去掉片段和末尾斜杠，使同一页面的常见写法能互相匹配。
func pageKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return normalizedPage(*u)
}

// 规范化副本，不改变原请求的查询串、片段和路径。
func normalizedPage(u url.URL) string {
	u.Fragment = ""
	u.Path = strings.TrimSuffix(u.Path, "/")
	if u.RawQuery != "" {
		u.RawQuery = u.Query().Encode()
	}
	return u.String()
}

// videoLink 优先选独立详情页，跳过指向原页面或父列表的回链，避免重复展开自身。
func (e flatEntry) videoLink(source string) string {
	for _, candidate := range []string{e.Page, e.URL} {
		u := webURL(candidate)
		if u == nil {
			continue
		}
		key := normalizedPage(*u)
		if key == source || e.Parent != "" && key == pageKey(e.Parent) {
			continue
		}
		// 已解析记录的 URL 可能只是临时流。接受独立页面和明确的浅层引用。
		// 只有普通媒体直链不带查询串时，才允许它作为缺少独立详情页的备用地址。
		if candidate == e.Page || e.Type == "url" || e.Type == "url_transparent" ||
			(mediaLink(u) && u.RawQuery == "") {
			return candidate
		}
	}
	return ""
}

// readPlaylist 验证从 1 开始的连续序号、声明数量及条目地址。
// 缺失、嵌套、截断或数量矛盾时返回 nil，交回原链接处理，不静默漏下部分视频。
func readPlaylist(r io.Reader, raw string) []string {
	source := pageKey(raw)
	var links []string
	expected := 0
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 8192), 128*1024)
	for sc.Scan() {
		var e flatEntry
		if len(links) >= maxExpandedLinks || json.Unmarshal(sc.Bytes(), &e) != nil || e.Index != len(links)+1 {
			return nil
		}
		for _, n := range []int{e.Count, e.Size} {
			if n != 0 {
				if n > maxExpandedLinks || (expected != 0 && n != expected) {
					return nil
				}
				expected = n
			}
		}
		link := e.videoLink(source)
		if link == "" {
			return nil
		}
		links = append(links, link)
	}
	if sc.Err() != nil || len(links) < 2 || (expected != 0 && len(links) != expected) {
		return nil
	}
	return links
}

// probePlaylist 读取工具输出的精简字段，异常退出或超时都不采用不完整列表。
func probePlaylist(ctx context.Context, p locations, raw string) []string {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	const fields = "%(.{_type,url,webpage_url,playlist_index,playlist_count,n_entries,playlist_webpage_url})j"
	cmd := downloader(p, probeArgs(fields, true))
	cmd.Stdin = strings.NewReader(raw + "\n")
	out, stop, err := p.startDownloader(ctx, cmd, false)
	if err != nil {
		return nil
	}
	defer stop()
	links := readPlaylist(out, raw)
	if links == nil {
		stop()
	}
	if err := cmd.Wait(); err != nil || ctx.Err() != nil {
		return nil
	}
	return links
}

// expandLinks 把真实的提取器接入批次展开流程，测试可单独替换探测函数。
func expandLinks(ctx context.Context, p locations, urls []string, concurrency int) ([]string, error) {
	return expandPlaylists(ctx, urls, concurrency, func(raw string) []string { return probePlaylist(ctx, p, raw) })
}

// runProbes 用有界数量的协程领取输入下标。调用方按下标存放结果，
// 因此慢链接不会改变最终的展示或下载顺序。
func runProbes(ctx context.Context, count, concurrency int, probe func(int)) {
	jobs := make(chan int, count)
	for i := range count {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(max(1, concurrency), maxConcurrency, count) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				probe(i)
			}
		})
	}
	wg.Wait()
}

// expandPlaylists 只为并行任务预展开，无法确认是完整列表的输入仍保留原网址。
func expandPlaylists(ctx context.Context, urls []string, concurrency int, probe func(string) []string) ([]string, error) {
	if concurrency <= 1 {
		return urls, ctx.Err()
	}
	groups := make([][]string, len(urls))
	runProbes(ctx, len(urls), concurrency, func(i int) {
		if mayBePlaylist(urls[i], len(urls) == 1) {
			groups[i] = probe(urls[i])
		}
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var result []string
	for i, group := range groups {
		if len(group) == 0 {
			group = urls[i : i+1]
		}
		for _, link := range group {
			if seen[link] {
				continue
			}
			// 合并后超限就回退到原输入，不能把前一千条误当作已经完整展开的任务。
			if len(result) == maxExpandedLinks {
				return urls, nil
			}
			seen[link] = true
			result = append(result, link)
		}
	}
	return result, nil
}

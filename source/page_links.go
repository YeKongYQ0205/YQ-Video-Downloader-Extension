package main

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// linkedVideo 仅识别当前 HTML 文档内的同源媒体或已知播放页。
// 相对链接先以当前页为基准补全，这里不执行脚本、不跟随导航，也不继续抓取子页面。
func linkedVideo(page *url.URL, source, href string) (string, string) {
	if href == "" || len(href) > 8192 {
		return "", ""
	}
	u, err := page.Parse(href)
	if err != nil || page.Scheme != u.Scheme || !strings.EqualFold(page.Host, u.Host) || u.User != nil {
		return "", ""
	}
	u.Fragment = ""
	ext := strings.ToLower(path.Ext(u.Path))
	base := strings.ToLower(path.Base(u.Path))
	if videoFile(ext) || ext == ".m3u8" || ext == ".mpd" ||
		base == "watch" && u.Query().Get("v") != "" || base == "view_video.php" && u.Query().Get("viewkey") != "" {
		raw := u.String()
		// 去重与排除自链接使用同一份规范化结果，实际地址保留原查询顺序。
		if link := webURL(raw); link != nil {
			if key := normalizedPage(*link); key != source {
				return raw, key
			}
		}
	}
	return "", ""
}

// attribute 按调用方给定的优先级取第一个非空属性，兼容标题和延迟加载封面的不同写法。
func attribute(token html.Token, keys ...string) string {
	for _, key := range keys {
		for _, a := range token.Attr {
			if a.Key == key && a.Val != "" {
				return strings.TrimSpace(a.Val)
			}
		}
	}
	return ""
}

// readPageLinks 流式扫描 HTML，把一个锚点内的标题、图片和文字合成一条记录。
func readPageLinks(r io.Reader, page *url.URL) inspection {
	var result inspection
	seen := make(map[string]int)
	source := normalizedPage(*page)
	var raw, key, label, poster, caption string
	// 遇到下一个链接、闭合标签或文档结尾时提交当前条目，随后清空累积字段。
	finish := func() {
		if raw == "" {
			return
		}
		item := fallbackItem(videoTarget{url: raw})
		label = cmp.Or(label, caption)
		if s := strings.Join(strings.Fields(label), " "); s != "" {
			item.Title = cleanTitle(s)
		}
		if poster != "" {
			if u, err := page.Parse(poster); err == nil && validThumbnail(u.String()) {
				item.Thumbnail = u.String()
			}
		}
		if i, ok := seen[key]; ok {
			// 海报和文字常分别链接到同一页面，合并两处信息而不重复生成卡片。
			old := &result.rows[i].item
			old.Thumbnail = cmp.Or(old.Thumbnail, item.Thumbnail)
			if label != "" {
				old.Title = item.Title
			}
		} else {
			seen[key] = len(result.rows)
			result.rows = append(result.rows, candidate{target: videoTarget{url: raw}, item: item})
		}
		raw, label, poster, caption = "", "", "", ""
	}
	// 限制单页读取量。超出字节数或结果数时明确提示，不能假定已经扫描完整页。
	const maxPageBytes = 4 << 20
	input := io.LimitedReader{R: r, N: maxPageBytes}
	tok := html.NewTokenizer(&input)
	tok.SetMaxBuf(1024 * 1024)
	for len(result.rows) <= maxExpandedLinks {
		kind := tok.Next()
		if kind == html.ErrorToken {
			finish()
			if input.N == 0 || tok.Err() != io.EOF {
				result.warning = "此页内容较多，可能只列出部分视频。"
			}
			break
		}
		if kind == html.TextToken && (raw == "" || label != "" || len(caption) >= 600) {
			continue
		}
		t := tok.Token()
		switch kind {
		case html.StartTagToken, html.SelfClosingTagToken:
			if t.Data == "a" {
				finish()
				raw, key = linkedVideo(page, source, attribute(t, "href"))
				if raw != "" {
					label = attribute(t, "title", "aria-label")
				}
			} else if t.Data == "img" && raw != "" {
				// 优先使用延迟加载的实际图片地址，图片说明只作为缺少链接标题时的备用文本。
				poster = attribute(t, "data-src", "data-original", "src")
				if label == "" {
					label = attribute(t, "alt", "title")
				}
			}
		case html.TextToken:
			caption += " " + t.Data
		case html.EndTagToken:
			if t.Data == "a" {
				finish()
			}
		}
	}
	if len(result.rows) > maxExpandedLinks {
		result.rows = result.rows[:maxExpandedLinks]
		result.warning = limitWarning
	}
	return result
}

// pageLinks 在提取器没有结果时提供静态网页候选。若已有列表，则只补充网址精确匹配的标题和封面，
// 避免把推荐区的无关视频追加到用户选择的列表里。
func pageLinks(ctx context.Context, raw string, original inspection) inspection {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return original
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return original
	}
	defer resp.Body.Close()
	mime := strings.ToLower(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || !(strings.HasPrefix(mime, "text/html") || strings.HasPrefix(mime, "application/xhtml+xml")) {
		return original
	}
	found := readPageLinks(resp.Body, req.URL)
	if len(found.rows) == 0 {
		return original
	}
	if len(original.rows) == 0 {
		return found
	}
	extra := make(map[string]*itemView, len(found.rows))
	for i := range found.rows {
		row := &found.rows[i]
		extra[pageKey(row.target.url)] = &row.item
	}
	for i := range original.rows {
		row := &original.rows[i]
		if m, ok := extra[pageKey(row.target.url)]; ok {
			row.item.Thumbnail = cmp.Or(row.item.Thumbnail, m.Thumbnail)
			if row.needsTitle() {
				row.item.Title = m.Title
			}
		}
	}
	return original
}

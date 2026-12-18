package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// 混入导航、广告、重复锚点、跨站地址和脚本文本，模拟只有链接而无内嵌播放器的列表页。
const anchorIndex = `<html><head><title>视频列表</title></head><body>
    <a href="/ads">推广</a><a href="/list?page=5">下一页</a>
    <a href="/list?page=4#top">返回顶部</a>
    <a href="/first.mp4?x=1&amp;y=2"><img data-src="https://poster.test/a.jpg" alt="封面"></a>
    <a href="/first.mp4?x=1&amp;y=2">第一期</a>
    <a href="./second.webm#fragment" title="第二期">第二个</a>
    <a href="javascript:alert(1)">ignored</a>
    <a href="https://other.test/other.mp4">跨站</a>
    <a href="/watch?v=three">第三期</a>
    <a href="/song.mp3">音频</a>
    <script>const fake='<a href="/fake.mp4">script</a>'</script>
</body></html>`

// 只保留当前站点的视频候选，合并同一地址的标题和封面，并正确处理相对路径和 HTML 实体。
func TestReadPageLinks(t *testing.T) {
	page, _ := url.Parse("https://host.test/list?page=4")
	found := readPageLinks(strings.NewReader(anchorIndex), page)
	if len(found.rows) != 3 || found.rows[0].target.url != "https://host.test/first.mp4?x=1&y=2" ||
		found.rows[0].item.Title != "第一期" || found.rows[0].item.Thumbnail != "https://poster.test/a.jpg" ||
		found.rows[1].item.Title != "第二期" || found.rows[1].target.url != "https://host.test/second.webm" ||
		found.rows[2].item.Title != "第三期" {
		t.Fatalf("bad results: %+v", found)
	}
}

func TestPageLinksExcludeReorderedSelfAndMergeDuplicates(t *testing.T) {
	page, _ := url.Parse("https://host.test/watch?v=one&lang=zh#top")
	html := `<a href="?lang=zh&amp;v=one#other">自身</a>
		<a href="?lang=zh&amp;v=two"><img data-src="/two.jpg"></a>
		<a href="?v=two&amp;lang=zh">第二集</a>
		<a href="https://other.test/watch?v=three">站外</a>`
	found := readPageLinks(strings.NewReader(html), page)
	if len(found.rows) != 1 || found.rows[0].item.Title != "第二集" || found.rows[0].item.Thumbnail != "https://host.test/two.jpg" ||
		found.rows[0].target.url != "https://host.test/watch?lang=zh&v=two" || page.Fragment != "top" {
		t.Fatalf("self-reference or metadata mismatch: %+v", found)
	}
}

// 本机索引页只允许检索当前页，若提前访问候选视频或翻页则失败。
func TestLocalAnchorIndex(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN to exercise a link-only index")
	}
	t.Setenv("NO_PROXY", "*")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/list?page=4" {
			t.Errorf("followed a link during search: %s", r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, anchorIndex)
	}))
	defer server.Close()
	source := server.URL + "/list?page=4"
	result := inspect(t.Context(), locations{bin: bin}, videoTarget{url: source}, true, "best")
	if len(result.rows) != 3 || result.rows[0].item.Title != "第一期" {
		t.Fatal(result)
	}
	orig := inspection{rows: []candidate{{target: videoTarget{url: server.URL + "/watch?v=three"}, item: itemView{Title: "视频 three"}}}}
	merged := pageLinks(t.Context(), source, orig)
	if len(merged.rows) != 1 || merged.rows[0].item.Title != "第三期" {
		t.Fatal("incorrect enrichment", merged)
	}
}

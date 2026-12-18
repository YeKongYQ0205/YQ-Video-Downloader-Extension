package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// 只有完整、可稳定寻址的列表才适合拆分。排除重复条目、临时直链、无效行和数量不符的结果。
func TestFlatPlaylist(t *testing.T) {
	const source = "https://site.test/profile?sort=recent&page=4"
	const first = `{"playlist_index":1,"n_entries":2,"_type":"url","url":"https://site.test/one"}` + "\n"
	const second = `{"playlist_index":2,"playlist_count":2,"webpage_url":"https://site.test/two","url":"https://cdn.test/tmp.mp4?expires=42"}`
	if got := readPlaylist(strings.NewReader(first+second), source); !slices.Equal(got, []string{"https://site.test/one", "https://site.test/two"}) {
		t.Fatal(got)
	}
	for _, data := range []string{
		first,
		first + second + "\ninvalid",
		first + first,
		first + `{"playlist_index":2,"webpage_url":"https://site.test/profile?page=4&sort=recent#x"}`,
		first + `{"playlist_index":2,"_type":"url","url":"file:///home/video"}`,
		first + `{"playlist_index":2,"url":"https://cdn.test/temp.mp4?expires=42"}`,
		first + `{"playlist_index":2,"n_entries":3,"webpage_url":"https://site.test/two"}`,
		`{"playlist_index":1,"playlist_count":1001,"webpage_url":"https://site.test/one"}`,
		`{"webpage_url":"https://site.test/one","url":"https://cdn.test/tmp.mp4"}`,
	} {
		if got := readPlaylist(strings.NewReader(data), source); got != nil {
			t.Errorf("unreliable list accepted: %v", got)
		}
	}
}

// 在单视频和列表混合时按原始输入顺序展开，检查不需要探测的地址不会产生多余请求。
func TestExpandMixedLinks(t *testing.T) {
	const page = "https://a.test/profile?page=4&order=new"
	const link = "https://a.test/clip.MP4?page=3"
	const other = "https://a.test/v?id=123"
	const list = "https://b.test/playlists/files"
	const fallback = "https://a.test/album/fallback"
	inputs := []string{page, link, other, list, fallback}
	got, err := expandPlaylists(t.Context(), inputs, 2, func(raw string) []string {
		switch raw {
		case page:
			return []string{"https://a.test/one", link}
		case list:
			return []string{other, "https://b.test/two"}
		case fallback:
			return nil
		default:
			t.Errorf("unexpected probe of %s", raw)
			return nil
		}
	})
	if err != nil || !slices.Equal(got, []string{"https://a.test/one", link, other, "https://b.test/two", fallback}) {
		t.Fatal(got, err)
	}
}

// 展开后超限要保留所有原始输入，调用方取消时及时结束并返回取消原因。
func TestExpandLimitAndCancel(t *testing.T) {
	inputs := []string{"https://a.test/playlist", "https://b.test/video.mp4"}
	got, err := expandPlaylists(t.Context(), inputs, 3, func(string) []string {
		links := make([]string, maxExpandedLinks)
		for i := range links {
			links[i] = fmt.Sprintf("https://a.test/item/%d", i)
		}
		return links
	})
	if err != nil || !slices.Equal(got, inputs) {
		t.Fatal("overflow must preserve all original inputs")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = expandPlaylists(ctx, inputs, 3, func(string) []string { cancel(); return nil })
	if err != context.Canceled {
		t.Fatal(err)
	}
}

// 在本机搭建临时网页，用随包工具验证播放列表预检结果，不依赖公开站点。
func TestLocalPlaylistProbe(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN to exercise the packaged downloader")
	}
	t.Setenv("NO_PROXY", "*")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/list?page=4" {
			t.Errorf("unexpected request: %s", r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><head><title>List</title></head><body><video controls src="/0.mp4"></video><video controls src="/1.mp4"></video></body></html>`)
	}))
	defer server.Close()
	got, err := expandLinks(t.Context(), locations{bin: bin}, []string{server.URL + "/list?page=4"}, 2)
	if err != nil || !slices.Equal(got, []string{server.URL + "/0.mp4", server.URL + "/1.mp4"}) {
		t.Fatal(got, err)
	}
}

// 中断一个尚未完成的本机请求，检查取消信号能结束外部程序并关闭网络连接。
func TestCancelLocalPlaylistProbe(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN to exercise the packaged downloader")
	}
	t.Setenv("NO_PROXY", "*")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("cancelled downloader did not close its connection")
		}
	}))
	defer server.Close()
	got, err := expandLinks(ctx, locations{bin: bin}, []string{server.URL + "/list"}, 2)
	if err != context.Canceled || got != nil {
		t.Fatalf("unexpected cancellation result: %v, %v", got, err)
	}
}

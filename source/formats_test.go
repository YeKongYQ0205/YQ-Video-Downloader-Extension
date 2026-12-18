package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// 同一份数据混合音轨、纯视频、成品视频、缩略图和无效选项，便于核对过滤和配对后的结果。
const sampleFormats = `[
 {"format_id":"sb0","ext":"mhtml","height":120,"vcodec":"images"},
 {"format_id":"en","ext":"m4a","vcodec":"none","acodec":"aac","tbr":128,"filesize":160000},
 {"format_id":"lq","ext":"mp4","height":240,"width":426,"vcodec":"avc","acodec":"aac"},
 {"format_id":"hd","ext":"mp4","height":720,"width":1280,"vcodec":"avc","acodec":"aac","tbr":2000},
 {"format_id":"full","ext":"mp4","height":1080,"width":1920,"vcodec":"avc","acodec":"none","tbr":3500,"filesize":4375000},
 {"format_id":"locked","has_drm":true,"ext":"mp4","height":2160,"width":3840},
 {"format_id":"bad/ba","ext":"mp4","height":2000}
]`

// 核对音视频合计大小、码率估算和未知字段。原始下载选择表达式只留在本地组件。
func TestFormatOptions(t *testing.T) {
	raw := `{"title":"sample","format_id":"hd","protocol":"m3u8_native","duration":10,"height":720}` + "\tnull\t" + sampleFormats
	row, _, ok := metadataRow(raw, videoTarget{url: "https://media.test/master.m3u8"}, false)
	opts := row.item.Options
	if !ok || len(opts) != 3 || row.item.Preferred != 2 || row.item.Format != "M3U8" {
		t.Fatalf("invalid variants: %+v", row)
	}
	if opts[0].selector != "full+en" || opts[0].Size != 4535000 || opts[0].Estimated || opts[0].Bitrate != 3628 {
		t.Fatal("audio accounting", opts[0])
	}
	if opts[1].Size != 2500000 || !opts[1].Estimated || opts[1].Width != 1280 {
		t.Fatal("bitrate estimate", opts[1])
	}
	if opts[2].Size != 0 || opts[2].Bitrate != 0 {
		t.Fatal("unknown fields must be left unknown")
	}
	encoded, _ := json.Marshal(opts)
	if strings.Contains(string(encoded), "full+en") {
		t.Fatal("native selector leaked to popup")
	}
}

// 解析响应缺少时长时用列表时长估算，非法时长不能制造看似精确的大小。
func TestDurationOnlyFromList(t *testing.T) {
	opts, _ := formatChoices(sampleFormats, "hd", 0)
	v := itemView{Options: opts, Duration: "01:02:03"}
	v.estimateSizes()
	if v.Options[1].Size != 3723*2000*125 || !v.Options[1].Estimated || v.Options[0].Estimated || v.Options[2].Size != 0 {
		t.Fatal("wrong estimate", v.Options)
	}
	for _, bad := range []string{"", "unknown", "12:91", "1:2:3:4"} {
		v.Duration, v.Options[1].Size = bad, 0
		v.estimateSizes()
		if v.Options[1].Size != 0 {
			t.Fatal("accepted invalid duration", bad)
		}
	}
}

// 每条视频的单独选择应在续传时复用，同时拒绝越界选项和被改写的格式选择表达式。
func TestIndividualFormatsAndResume(t *testing.T) {
	opts, _ := formatChoices(sampleFormats, "hd", 10)
	c := videoCatalog{id: "new", rows: []candidate{
		{target: videoTarget{url: "https://a.test/1"}, item: itemView{Options: opts}},
		{target: videoTarget{url: "https://a.test/2"}, item: itemView{Options: opts}},
		{target: videoTarget{url: "https://a.test/3"}, item: itemView{Options: opts}},
	}}
	for _, bad := range []map[int]int{{2: 1}, {4: 1}, {1: 0}, {1: 4}, {1: -1}} {
		if _, ok := c.selection(request{ID: c.id, Selected: []int{1, 3}, Formats: bad}); ok {
			t.Fatal("invalid format choice accepted", bad)
		}
	}
	b, ok := c.selection(request{ID: c.id, Selected: []int{3, 1}, Formats: map[int]int{1: 2, 3: 1}})
	if !ok || !slices.Equal(b.FormatIDs, []string{"hd", "full+en"}) {
		t.Fatal(b)
	}
	b.Quality = "720"
	p, _ := parallelFixture(t)
	if os.MkdirAll(p.work, 0700) != nil || p.save(b) != nil {
		t.Fatal("save")
	}
	restored, err := p.load()
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range b.FormatIDs {
		args := downloadArgs(p, restored, i)
		at := slices.Index(args, "-f")
		if at < 0 || args[at+1] != want || slices.Contains(args, "bv*[height<=?720]+ba/b[height<=?720]") {
			t.Fatal("format override not restored", args)
		}
	}
	for _, bad := range []string{"--exec", "1+2+3", "137/best", "https://host/test", "a\n--test", "a,137", "[height>0]"} {
		b.FormatIDs[0] = bad
		if b.validSelection() {
			t.Fatal("invalid selector accepted", bad)
		}
	}
}

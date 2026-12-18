package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// 使用字面量替换，不把用户模板交给命令解释器或下载器。空模板保留旧版命名。
var nameToken = regexp.MustCompile(`\{(?:剧名|集号|标题|画质|编码|序号)\}`)

const invalidFilename = `\/:*?"<>|`
const namingHelp = "请使用 80 字以内的命名模板，至少包含一个有效字段，勿输入路径或特殊符号。"

func validNaming(s string) bool {
	if s == "" {
		return true
	}
	if cleanTitle(s) != s || len([]rune(s)) > 80 || strings.ContainsAny(s, invalidFilename+"%") {
		return false
	}
	literal := nameToken.ReplaceAllString(s, "")
	return literal != s && !strings.ContainsAny(literal, "{}")
}

// 界面与断点中只保留规范化的编码标签，不保存原始媒体描述。
func codecLabel(codec string) string {
	c := strings.ToLower(codec)
	switch {
	case strings.HasPrefix(c, "avc"), c == "h.264", c == "h264":
		return "H.264"
	case strings.HasPrefix(c, "hev"), strings.HasPrefix(c, "hvc"), c == "h.265", c == "h265":
		return "H.265"
	case strings.HasPrefix(c, "av01"), c == "av1":
		return "AV1"
	case strings.HasPrefix(c, "vp09"), c == "vp9":
		return "VP9"
	case c == "vp8":
		return "VP8"
	case c == "mpeg4", c == "mpeg-4", strings.HasPrefix(c, "mp4v"):
		return "MPEG-4"
	case c == "mpeg2video", c == "mpeg-2":
		return "MPEG-2"
	case c == "theora":
		return "Theora"
	}
	return ""
}

type nameFields struct {
	Series   string `json:"series,omitempty"`
	Episode  string `json:"episode"`
	Title    string `json:"title"`
	Height   int    `json:"height,omitempty"`
	Codec    string `json:"codec,omitempty"`
	Numbered bool   `json:"numbered,omitempty"`
	Suffix   int    `json:"suffix,omitempty"` // 原序号被天然标题占用时记录备用号，旧任务仍按行号补号。
}

func (r candidate) nameFields(original, choice int) nameFields {
	item := r.item
	if r.target.index > 0 {
		original = r.target.index
	}
	title := cleanTitle(item.Title)
	if ext := filepath.Ext(title); savedMedia(strings.ToLower(ext)) {
		title = cleanTitle(strings.TrimSuffix(title, ext))
	}
	f := nameFields{Series: cleanTitle(item.Series), Episode: cmp.Or(cleanTitle(item.Episode), strconv.Itoa(original)), Title: cmp.Or(title, "视频"), Height: item.Height, Codec: codecLabel(item.Codec)}
	if choice == 0 {
		choice = item.Preferred
	}
	if choice > 0 && choice <= len(item.Options) {
		opt := item.Options[choice-1]
		f.Height, f.Codec = cmp.Or(opt.Edge, opt.Height), codecLabel(opt.Codec)
	}
	return f
}

func (t task) validNames() bool {
	if t.Naming == "" {
		return len(t.Names) == 0
	}
	if !validNaming(t.Naming) || len(t.Names) != len(t.URLs) || len(t.Selection) != len(t.URLs) {
		return false
	}
	for _, f := range t.Names {
		if f.Suffix < 0 || f.Suffix > 2*maxExpandedLinks || f.Suffix != 0 && !f.Numbered {
			return false
		}
		if f.Title == "" || f.Episode == "" || f.Height < 0 || f.Height >= 100000 || codecLabel(f.Codec) != f.Codec || cleanTitle(f.Series) != f.Series ||
			cleanTitle(f.Title) != f.Title || cleanTitle(f.Episode) != f.Episode {
			return false
		}
	}
	return true
}

// 先保留所有原名，再给重名项补号。按清洗和截短后的实际名称比较，避免补出的
// “片名 (01)”再次占用另一项原有标题。备用号从批次末尾开始，不抢占后续行号。
func (t task) disambiguate() {
	reserved := make(map[string]int, len(t.Names))
	for i := range t.Names {
		key := strings.ToLower(t.stem(i, 1080, "h264"))
		if j, ok := reserved[key]; ok {
			t.Names[i].Numbered = true
			t.Names[j].Numbered = true
		} else {
			reserved[key] = i
		}
	}
	next := len(t.Names)
	for i, f := range t.Names {
		if !f.Numbered {
			continue
		}
		for {
			key := strings.ToLower(t.stem(i, 1080, "h264"))
			if _, taken := reserved[key]; !taken {
				reserved[key] = i
				break
			}
			next++
			t.Names[i].Suffix = next
		}
	}
}

// 过长的剧名和标题优先缩短，尽量为集号、画质及编码保留位置。扩展名始终取实际输出。
func (t task) stem(i, height int, codec string) string {
	f := t.Names[i]
	quality := "画质未知"
	if h := cmp.Or(height, f.Height); h > 0 && h < 100000 {
		quality = strconv.Itoa(h) + "P"
	}
	code := cmp.Or(codecLabel(codec), f.Codec, "编码未知")
	suffix := ""
	if f.Numbered {
		suffix = fmt.Sprintf(" (%02d)", cmp.Or(f.Suffix, i+1))
	}
	limit := 90 - len(suffix)
	// 先算固定字段占用，再分配剧名和标题的字符预算。复用已编译的字段规则，不为每行构建替换器。
	fields := map[string]string{"{集号}": shorten(f.Episode, 24), "{画质}": quality, "{编码}": code, "{序号}": fmt.Sprintf("%02d", i+1)}
	series := cmp.Or(f.Series, f.Title)
	seriesCount, titleCount := strings.Count(t.Naming, "{剧名}"), strings.Count(t.Naming, "{标题}")
	seriesLen, titleLen := len([]rune(series)), len([]rune(f.Title))
	fixed := len([]rune(t.Naming)) - 4*(seriesCount+titleCount)
	for token, value := range fields {
		fixed += (len([]rune(value)) - len([]rune(token))) * strings.Count(t.Naming, token)
	}
	width := limit
	for width > 2 && fixed+seriesCount*min(seriesLen, width)+titleCount*min(titleLen, width) > limit {
		width--
	}
	fields["{剧名}"], fields["{标题}"] = shorten(series, width), shorten(f.Title, width)
	name := nameToken.ReplaceAllStringFunc(t.Naming, func(token string) string { return fields[token] })
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(invalidFilename, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(strings.TrimSpace(shorten(name, limit)), ". ")
	if name == "" {
		name = "视频"
	}
	if !filepath.IsLocal(name + ".mp4") {
		name = "_" + shorten(name, limit-1)
	}
	return name + suffix
}

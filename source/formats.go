package main

import (
	"cmp"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// formatOption 是提供给浏览器的画质摘要。界面只提交行号和选项号，
// 内部 selector 由本地目录解析，恢复任务时重新校验。
type formatOption struct {
	Ext       string `json:"ext"`
	Codec     string `json:"codec,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Edge      int    `json:"edge,omitempty"` // 竖屏视频按短边标注画质，保留原始宽高。
	Size      int64  `json:"size,omitempty"`
	Estimated bool   `json:"estimated,omitempty"`
	Bitrate   int    `json:"bitrate,omitempty"` // 单位为千比特每秒。
	selector  string
	split     bool
}

// mediaFormat 只接收计算画质所需的元数据。文件大小以字节计，码率以千比特每秒计。
type mediaFormat struct {
	ID     string `json:"format_id"`
	Ext    string
	Width  int
	Height int
	Video  string `json:"vcodec"`
	Audio  string `json:"acodec"`
	TBR    float64
	VBR    float64
	ABR    float64
	Size   float64 `json:"filesize"`
	Approx float64 `json:"filesize_approx"`
	DRM    any     `json:"has_drm"`
}

// 格式标记和扩展名分别限制字符集合，防止将整段下载器筛选表达式当作普通编号。
var formatToken = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,95}$`)
var extensionToken = regexp.MustCompile(`^[a-zA-Z0-9]{1,8}$`)

// validFormat 只允许一个格式编号，或用一个加号连接的视频、音频编号。
func validFormat(s string) bool {
	a, b, split := strings.Cut(s, "+")
	return formatToken.MatchString(a) && (!split || formatToken.MatchString(b))
}

// usable 排除标记为受保护的流、无效尺寸和非媒体资源。尺寸未知时暂时保留零值。
func (f mediaFormat) usable() bool {
	return (f.DRM == nil || f.DRM == false) && formatToken.MatchString(f.ID) &&
		extensionToken.MatchString(f.Ext) && f.Ext != "mhtml" && f.Ext != "none" &&
		f.Height >= 0 && f.Height < 100000 && f.Width >= 0 && f.Width < 100000
}

// measure 优先使用精确字节数，其次是来源给出的近似值，最后根据时长和码率估算。
// 千比特每秒乘以秒数再乘 125 得到字节数，任何推算值都要保留估算标记。
func (f mediaFormat) measure(seconds float64) formatOption {
	out := formatOption{selector: f.ID, Ext: strings.ToUpper(f.Ext), Width: f.Width, Height: f.Height}
	out.Codec = codecLabel(f.Video)
	rate := f.TBR
	if rate <= 0 {
		rate = f.VBR + f.ABR
	}
	switch {
	case f.Size > 0 && f.Size < 9e15:
		out.Size = int64(f.Size)
	case f.Approx > 0 && f.Approx < 9e15:
		out.Size = int64(f.Approx)
		out.Estimated = true
	case rate > 0 && seconds > 0 && seconds*rate*125 < 9e15:
		out.Size = int64(math.Round(seconds * rate * 125))
		out.Estimated = true
	}
	// 反推的码率只用于展示和排序，不能把近似文件大小变成精确值。
	if rate <= 0 && out.Size > 0 && seconds > 0 {
		rate = float64(out.Size) * 8 / seconds / 1000
	}
	if rate > 0 && rate < 1e9 {
		out.Bitrate = int(math.Round(rate))
	}
	return out
}

// estimateSizes 用检索列表中的时长补齐缺失的大小。仅在格式有可用码率时计算，
// 已有的精确值或近似值都要保留。
func (v *itemView) estimateSizes() {
	if len(v.Options) == 0 || v.Duration == "" {
		return
	}
	parts := strings.Split(v.Duration, ":")
	if len(parts) > 3 {
		return
	}
	// 逐段按六十进制累加，首段以外的分、秒必须小于 60。
	seconds := 0
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n >= 3600000 || (i > 0 && n >= 60) {
			return
		}
		seconds = 60*seconds + n
		if seconds >= 3600000 {
			return
		}
	}
	for i := range v.Options {
		f := &v.Options[i]
		if f.Size == 0 && f.Bitrate > 0 && seconds > 0 {
			estimate := (mediaFormat{TBR: float64(f.Bitrate)}).measure(float64(seconds))
			f.Size, f.Estimated = estimate.Size, estimate.Estimated
		}
	}
}

// combineAudio 合并一条视频轨和一条音频轨。任一轨缺少大小或码率，
// 对应的合计就保持未知，避免把单轨体积显示成完整成品体积。
func combineAudio(video, audio formatOption) formatOption {
	video.selector += "+" + audio.selector
	if video.Size > 0 && audio.Size > 0 {
		video.Size += audio.Size
		video.Estimated = video.Estimated || audio.Estimated
	} else {
		video.Size = 0
		video.Estimated = false
	}
	if video.Bitrate > 0 && audio.Bitrate > 0 {
		video.Bitrate += audio.Bitrate
	} else {
		video.Bitrate = 0
	}
	// 界面容器名称与下载阶段指定的合并格式保持一致。
	video.Ext = "MP4"
	return video
}

// formatChoices 把原始格式列表压缩为菜单选项。先尝试复用下载器选定的音频，
// 再优先选择 M4A。相同条件下沿用来源排序，靠后的兼容轨道优先。
func formatChoices(raw string, selected string, seconds float64) ([]formatOption, int) {
	var formats []mediaFormat
	if json.Unmarshal([]byte(raw), &formats) != nil {
		return nil, 0
	}
	_, preferredAudio, _ := strings.Cut(selected, "+")
	var audio mediaFormat
	for _, f := range formats {
		if !f.usable() || f.Video != "none" || f.Audio == "none" || f.Audio == "" {
			continue
		}
		if f.ID == preferredAudio {
			audio = f
			break
		}
		if audio.Ext != "m4a" || f.Ext == "m4a" {
			audio = f
		}
	}
	track := audio.measure(seconds)
	var choices []formatOption
	type key struct {
		ext           string
		width, height int
	}
	index := make(map[key]int)
	for _, f := range formats {
		if !f.usable() || f.Video == "none" || (f.Height == 0 && f.Width == 0 && f.ID != selected) {
			continue
		}
		opt := f.measure(seconds)
		if f.Audio == "none" && audio.ID != "" {
			opt = combineAudio(opt, track)
		}
		// 同容器、同尺寸只保留一项，已选中的精确格式不能被后续重复项覆盖。
		k := key{opt.Ext, opt.Width, opt.Height}
		if i, ok := index[k]; ok {
			if choices[i].selector != selected {
				choices[i] = opt
			}
		} else {
			index[k] = len(choices)
			choices = append(choices, opt)
		}
	}
	// 先按高度和宽度降序排列。相同分辨率优先展示 MP4，再按其他扩展名和码率排序。
	sort.SliceStable(choices, func(i, j int) bool {
		a, b := choices[i], choices[j]
		if order := cmp.Or(a.Height-b.Height, a.Width-b.Width); order != 0 {
			return order > 0
		}
		if a.Ext != b.Ext {
			return a.Ext == "MP4" || (b.Ext != "MP4" && a.Ext < b.Ext)
		}
		return a.Bitrate > b.Bitrate
	})
	// 限制单条消息携带的选项数。若默认格式落在截取范围外，保留它并修正从 1 开始的序号。
	const limit = 48
	preferred := slices.IndexFunc(choices, func(f formatOption) bool { return f.selector == selected })
	if preferred >= limit {
		choices[limit-1] = choices[preferred]
		preferred = limit - 1
	}
	return choices[:min(len(choices), limit)], preferred + 1
}

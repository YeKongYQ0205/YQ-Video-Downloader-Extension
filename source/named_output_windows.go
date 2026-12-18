package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 按行号隔离待核验成品。自定义命名使用固定文件名，默认命名沿用下载器生成的名称。
func (p locations) readyDir(t task, i int) string {
	return filepath.Join(p.parts(t.ID), fmt.Sprintf("%02d", i+1), "ready")
}

var errMediaInvalid = errors.New("成品长度、轨道或时长未通过核验，未计入已完成。请重新解析或重试。")

// 强制解复用器和本地文件协议，不让异常内容以在线播放清单的形式被再次请求。
var mediaDemuxer = map[string]string{
	".mp4": "mov", ".m4v": "mov", ".mov": "mov", ".3gp": "mov", ".m4a": "mov",
	".mkv": "matroska", ".webm": "matroska", ".ts": "mpegts", ".flv": "flv",
	".avi": "avi", ".wmv": "asf", ".mpg": "mpeg", ".mpeg": "mpeg", ".ogv": "ogg", ".mp3": "mp3",
}

type mediaInfo struct {
	Streams []struct {
		Kind          string `json:"codec_type"`
		Codec         string `json:"codec_name"`
		Width, Height int
		Duration      string
		Disposition   struct {
			Cover int `json:"attached_pic"`
		}
	}
	Format struct{ Duration string }
}

func readMedia(ctx context.Context, p locations, path, demuxer string) (mediaInfo, bool) {
	var m mediaInfo
	if demuxer == "" || stateFile(path) != nil {
		return m, false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := dyTool(ctx, p, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-f", demuxer,
		"-show_entries", "stream=codec_type,codec_name,width,height,duration:stream_disposition=attached_pic:format=duration", "-of", "json", path).Output()
	if err != nil || json.Unmarshal(out, &m) != nil {
		return mediaInfo{}, false
	}
	return m, len(m.Streams) > 0
}

// 单轨视频允许无声，音频文件不要求视频。附带的封面不能视作视频流。
func (m mediaInfo) tracks(duration int64, width, height int) (int, string, bool) {
	var h int
	var codec string
	var audio bool
	for _, s := range m.Streams {
		if s.Codec == "" || s.Codec == "unknown" || s.Disposition.Cover != 0 {
			continue
		}
		if duration > 0 && s.Duration != "" && s.Duration != "N/A" && !durationMatches(s.Duration, duration) {
			continue
		}
		switch s.Kind {
		case "audio":
			audio = true
		case "video":
			if h == 0 && s.Height > 0 && s.Height < 100000 && s.Width > 0 && (width == 0 || s.Width == width) && (height == 0 || s.Height == height) {
				h, codec = s.Height, codecLabel(s.Codec)
			}
		}
	}
	return h, codec, audio
}

// 估算、转封装、分轨总大小都不能用作成品精确长度。
func (t task) exactBytes(i int, ext string) int64 {
	if i >= len(t.Estimates) || i >= len(t.Selection) || t.Selection[i] != 0 {
		return 0
	}
	e := t.Estimates[i]
	if !e.Direct || e.Estimated || e.Merge || e.Bytes <= 0 {
		return 0
	}
	u := webURL(t.URLs[i])
	if u == nil || !strings.EqualFold(filepath.Ext(u.Path), ext) {
		return 0
	}
	return e.Bytes
}

func (p locations) finishMedia(ctx context.Context, t task, i int, path string, c downloadCommand) error {
	dir := p.out(t)
	staged := len(t.Selection) > 0
	if staged {
		dir = p.readyDir(t, i)
	}
	name, ext := filepath.Base(path), filepath.Ext(path)
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Dir(path), dir) || !validOutputName(name) ||
		t.Naming != "" && name != "media"+ext || p.ownedParts(t.ID) != nil || storagePath(dir) != nil || p.prepareRoot(p.out(t)) != nil {
		return errors.New(outputMissing)
	}
	info, err := outputInfo(dir, name)
	if err != nil {
		return err
	}
	if !staged && t.existing[strings.ToLower(name)] {
		return errOutputConflict
	}
	suffix := strings.ToLower(ext)
	expected := t.exactBytes(i, suffix)
	m, ok := readMedia(ctx, p, path, mediaDemuxer[suffix])
	if ctx.Err() != nil {
		return ctx.Err()
	}
	height, codec, audio := m.tracks(c.duration, 0, 0)
	audioOnly := suffix == ".mp3" || suffix == ".m4a"
	needAudio := audioOnly || c.estimate.Merge || i < len(t.FormatIDs) && strings.Contains(t.FormatIDs[i], "+")
	if !ok || expected > 0 && info.Size != expected || !audioOnly && height == 0 || needAudio && !audio ||
		c.duration > 0 && !durationMatches(m.Format.Duration, c.duration) {
		if staged {
			// 只隔离本项的暂存文件，重试时下载器可重新生成原文件名，用户目录不动。
			bad := filepath.Join(dir, fmt.Sprintf("unverified-%d%s", time.Now().UnixNano(), ext))
			if _, err := os.Lstat(bad); !os.IsNotExist(err) || os.Rename(path, bad) != nil {
				return errors.New(outputMissing)
			}
		}
		return errMediaInvalid
	}
	if final, err := outputInfo(dir, name); err != nil || final != info {
		return errOutputConflict
	}
	if !staged {
		return p.recordOutput(t, i, path)
	}
	if t.Naming != "" {
		name = t.stem(i, height, codec) + ext
	}
	dst := filepath.Join(p.out(t), name)
	if err := p.publishOutput(ctx, t, i, path, dst); err != nil {
		return err
	}
	// 默认模板的跨盘复制仍按并发峰值预算，只释放已成功移交且属性未变的本项暂存副本。
	if t.Naming == "" && !strings.EqualFold(filepath.VolumeName(path), filepath.VolumeName(dst)) {
		if got, err := outputInfo(dir, info.Name); err == nil && got == info {
			_ = os.Remove(path)
		}
	}
	return nil
}

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// 只有显式启用联网测试才请求公开页面，不使用已登录的浏览器配置和日常下载目录。
// 用同一季的整季、第 1 集和第 12 集链接核对列表顺序与初始勾选，再检查普通投稿。
func TestBiliPublicList(t *testing.T) {
	if os.Getenv("YQ_BILI_LIVE") != "1" {
		t.Skip("set YQ_BILI_LIVE=1 to check public bilibili metadata")
	}
	for _, test := range []struct {
		url   string
		picks []int
	}{
		{ss1177, nil}, {ep34489, []int{1}},
		{"https://www.bilibili.com/bangumi/play/ep34500?spm_id_from=333.337.0.0", []int{12}},
	} {
		list := inspect(t.Context(), locations{}, videoTarget{url: test.url}, true, "best")
		c, picks := episodeChoices(t, list)
		t.Logf("source %s, rows %d, selected %v, warning %s", biliTarget(test.url), len(c.rows), picks, c.warning)
		if len(c.rows) != 23 || c.rows[0].target.url != ep34489 || c.rows[11].target.url != biliHome+"bangumi/play/ep34500" ||
			c.warning != "" || !slices.Equal(picks, test.picks) {
			t.Error("unexpected season or episode selection")
		} else if c.rows[11].item.Series == "" || c.rows[11].item.Episode != "12" {
			t.Error("episode title or series unavailable for custom naming")
		}
	}
	list := inspect(t.Context(), locations{}, videoTarget{url: "https://www.bilibili.com/video/BV1GJ411x7h7"}, true, "best")
	if c, picks := episodeChoices(t, list); len(c.rows) == 0 || len(picks) != 0 {
		t.Error("ordinary video lost or preselected")
	}
}

// 在游客环境中分别检查完整播放、仅可试看和普通投稿，防止把低清试看当作完整视频。
func TestBiliPublicPlay(t *testing.T) {
	if os.Getenv("YQ_BILI_LIVE") != "1" {
		t.Skip("set YQ_BILI_LIVE=1 to check public playback")
	}
	for _, raw := range []string{ep34489, biliHome + "bangumi/play/ep34500", biliHome + "video/BV1GJ411x7h7"} {
		item := biliResolve(t.Context(), videoTarget{url: raw}, "best", false).item
		t.Log(biliTarget(raw), item.Status, item.Height, item.Message)
		if item.Status == "error" || (raw == ep34489 && item.Status != "resolved") || (raw == biliHome+"bangumi/play/ep34500" && item.Status != "preview") {
			t.Error("unexpected access status")
		}
	}
}

// 单独启用的完整传输测试会实际下载媒体。使用测试临时目录和随包工具，
// 由 ffprobe 检查最终文件同时包含音视频且时长完整，避免仅凭网页元数据判定成功。
func TestBiliPublicTransfer(t *testing.T) {
	if os.Getenv("YQ_BILI_TRANSFER") != "1" || os.Getenv("VB_BIN") == "" {
		t.Skip("set YQ_BILI_TRANSFER=1 and VB_BIN to verify a full test transfer")
	}
	p, _ := parallelFixture(t)
	p.bin = os.Getenv("VB_BIN")
	batch := newTask([]string{ep34489})
	batch.Concurrency, batch.Expanded, batch.Selection = 1, true, []int{0}
	events := make(chan event, 16)
	go prepareBatch(t.Context(), p, batch, events)
	for ev := range events {
		if ev.end == nil {
			continue
		}
		if !ev.ok {
			t.Fatal("transfer failed", ev.state.Message)
		}
		break
	}
	files, _ := filepath.Glob(filepath.Join(p.out(batch), "*.mp4"))
	if len(files) != 1 {
		t.Fatal("missing video")
	}
	var probe struct {
		Streams []struct {
			Type          string `json:"codec_type"`
			Height, Width int
		}
		Format struct{ Duration string }
	}
	out, err := exec.Command(filepath.Join(p.bin, "ffprobe.exe"), "-v", "error", "-show_entries", "stream=codec_type,height,width:format=duration", "-of", "json", files[0]).Output()
	if err != nil || json.Unmarshal(out, &probe) != nil {
		t.Fatal("ffprobe failed")
	}
	duration, _ := strconv.ParseFloat(probe.Format.Duration, 64)
	var video, audio bool
	for _, s := range probe.Streams {
		if s.Type == "video" && s.Height >= 480 {
			video = true
		}
		if s.Type == "audio" {
			audio = true
		}
		t.Log(s.Type, s.Width, s.Height)
	}
	t.Log("duration", duration)
	if !audio || !video || duration < 1448 || duration > 1452 {
		t.Fatal("incomplete media")
	}
}

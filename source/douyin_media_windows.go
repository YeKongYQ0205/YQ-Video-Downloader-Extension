//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// 媒体工具只读已落盘的本地 MP4，强制使用 MOV/MP4 解复用器，不允许把输入识别成远程播放列表。
func dyTool(ctx context.Context, p locations, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(p.bin, name+".exe"), args...)
	cmd.Dir = p.bin
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

func durationMatches(s string, duration int64) bool {
	sec, err := strconv.ParseFloat(s, 64)
	if err != nil || !(sec > 0) || math.IsInf(sec, 0) {
		return false
	}
	expected := float64(duration) / 1000
	return expected == 0 || math.Abs(sec-expected) <= max(0.5, min(2, expected*0.015))
}

func dyProbe(ctx context.Context, p locations, plan douyinPlan, path string) bool {
	m, ok := readMedia(ctx, p, path, "mov")
	if !ok || !durationMatches(m.Format.Duration, plan.duration) {
		return false
	}
	h, _, audio := m.tracks(plan.duration, plan.track.Width, plan.track.Height)
	return h > 0 && (audio || !plan.track.Split && !plan.track.NeedAudio)
}

// 文件名以固定站点名或批次编号开头，避免 Windows 保留设备名、路径分隔符及过长标题。
func dyName(t task, i int, plan douyinPlan) string {
	if t.Naming != "" {
		return t.stem(i, plan.track.edge(), plan.track.Codec) + ".mp4"
	}
	prefix := "抖音 - "
	if len(t.URLs) > 1 {
		prefix = fmt.Sprintf("%02d - ", i+1)
	}
	title := []rune(strings.Map(func(r rune) rune {
		if strings.ContainsRune(`\/:*?"<>|`, r) {
			return '_'
		}
		return r
	}, cleanTitle(plan.item.Title)))
	return prefix + strings.TrimSpace(string(title[:min(len(title), 70)])) + " [" + plan.id + "].mp4"
}

// 成品移入后、写归档前若进程被中断，重试可能遇到同名文件。
// 只在逐字节核对完全一致时补记归档，不接管目录联接或其他同名内容。
func dyPublished(ctx context.Context, src, dst string) bool {
	if stateFile(dst) != nil {
		return false
	}
	a, e := os.Open(src)
	if e != nil {
		return false
	}
	defer a.Close()
	b, e := os.Open(dst)
	if e != nil {
		return false
	}
	defer b.Close()
	sa, ea := a.Stat()
	sb, eb := b.Stat()
	if ea != nil || eb != nil || sa.Size() == 0 || sa.Size() != sb.Size() {
		return false
	}
	x, y := make([]byte, 128<<10), make([]byte, 128<<10)
	for left := sa.Size(); left > 0; {
		if ctx.Err() != nil {
			return false
		}
		n := min(int64(len(x)), left)
		if _, err := io.ReadFull(a, x[:n]); err != nil {
			return false
		}
		if _, err := io.ReadFull(b, y[:n]); err != nil || !bytes.Equal(x[:n], y[:n]) {
			return false
		}
		left -= n
	}
	return true
}

// 先在同盘准备完整结果，最后原子移入。MoveFileEx 不传替换标志，绝不覆盖用户同名文件。
// 自选目录在另一块盘时，分片仍留在原续传目录，只把核验过的文件复制到目标盘。
func dyPublish(ctx context.Context, src, dst string) error {
	return moveMedia(ctx, src, dst, nil)
}

func moveMedia(ctx context.Context, src, dst string, beforeMove func(string) error) error {
	if _, err := os.Lstat(dst); err == nil {
		if beforeMove != nil {
			return errOutputConflict
		}
		if dyPublished(ctx, src, dst) {
			return nil
		}
		return dyStorage
	} else if !os.IsNotExist(err) {
		return dyStorage
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !strings.EqualFold(filepath.VolumeName(src), filepath.VolumeName(dst)) {
		input, err := os.Open(src)
		if err != nil {
			return dyStorage
		}
		defer input.Close()
		staged, err := os.CreateTemp(filepath.Dir(dst), ".yq-*.tmp")
		if err != nil {
			return dyStorage
		}
		defer os.Remove(staged.Name())
		defer staged.Close()
		buf := make([]byte, 512<<10)
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			n, err := input.Read(buf)
			if n > 0 {
				if _, e := staged.Write(buf[:n]); e != nil {
					return dyStorage
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return dyStorage
			}
		}
		if staged.Sync() != nil || staged.Close() != nil {
			return dyStorage
		}
		src = staged.Name()
	}
	from, e1 := windows.UTF16PtrFromString(src)
	to, e2 := windows.UTF16PtrFromString(dst)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if beforeMove != nil {
		if err := beforeMove(src); err != nil {
			return err
		}
	}
	if e1 != nil || e2 != nil || windows.MoveFileEx(from, to, 0) != nil {
		return dyStorage
	}
	return nil
}

// 分轨只做无损封装，明确选择这一档视频及其配对音频。全部核验通过且完成移动才登记成功。
func dyFinish(ctx context.Context, p locations, t task, i int, plan douyinPlan, parts []string) error {
	path := parts[0]
	if plan.track.Split {
		tmp, err := os.CreateTemp(filepath.Dir(path), "merge-*.mp4")
		if err != nil {
			return dyStorage
		}
		path = tmp.Name()
		defer os.Remove(path)
		if tmp.Close() != nil {
			return dyStorage
		}
		cmd := dyTool(ctx, p, "ffmpeg", "-nostdin", "-v", "error", "-y", "-protocol_whitelist", "file", "-f", "mov", "-i", parts[0], "-protocol_whitelist", "file", "-f", "mov", "-i", parts[1], "-map", "0:v:0", "-map", "1:a:0", "-c", "copy", "-f", "mp4", path)
		if cmd.Run() != nil {
			return dyIncomplete
		}
	}
	if !dyProbe(ctx, p, plan, path) {
		return dyIncomplete
	}
	dst := filepath.Join(p.out(t), dyName(t, i, plan))
	if err := p.publishOutput(ctx, t, i, path, dst); err != nil {
		if err == errOutputConflict {
			return err
		}
		return dyStorage
	}
	if replaceState(p.archive(t.ID, i), []byte("douyin "+plan.id+"\n")) != nil {
		return dyStorage
	}
	return nil
}

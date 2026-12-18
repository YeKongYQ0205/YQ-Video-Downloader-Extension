package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// 只在一次取流产生的命令之间共享视频轨身份。无需保存播放地址、Cookie 或账号信息。
// 部分分片仍属于原线路。音频失败后，仅完整落盘的同一视频格式可以移交给下次尝试。
type biliRetryVideo struct {
	id, codec      string
	width, height  int
	size, duration int64
}

func (c downloadCommand) tempDir() string {
	for _, arg := range c.args {
		if dir, ok := strings.CutPrefix(arg, "temp:"); ok {
			return dir
		}
	}
	return ""
}

type biliLegacyPart struct {
	oldName, name string
	size          int64
}

// 仅从本次核验的标题正向推算旧版在简体中文 Windows 上产生的分片名。
// 不猜测或解码用户文件名。模板会截短或改写的名称不参与迁移。
func biliLegacyParts(t task, i int, title string, formats []biliFormat) []biliLegacyPart {
	if title == "" || len([]rune(title)) > 85 {
		return nil
	}
	const mbErrInvalidChars = 0x8
	raw := []byte(title)
	buf := make([]uint16, len(raw))
	n, err := windows.MultiByteToWideChar(936, mbErrInvalidChars, &raw[0], int32(len(raw)), &buf[0], int32(len(buf)))
	if err != nil || n == 0 || n > 85 {
		return nil
	}
	old := windows.UTF16ToString(buf[:n])
	if old == title || strings.ContainsAny(old+title, invalidFilename) {
		return nil
	}
	if len(t.URLs) > 1 {
		prefix := fmt.Sprintf("%02d - ", i+1)
		old, title = prefix+old, prefix+title
	}
	var parts []biliLegacyPart
	for _, f := range formats {
		if f.Size <= 0 {
			continue
		}
		suffix := "." + f.Ext + ".part"
		if len(formats) > 1 {
			suffix = ".f" + f.ID + suffix
		}
		parts = append(parts, biliLegacyPart{old + suffix, title + suffix, f.Size})
	}
	return parts
}

// 仅在原批次、原线路目录内给未传完的同一轨道改名。冲突、取消或无法核验时原样保留。
func (c downloadCommand) resumeBiliParts(ctx context.Context, p locations, t task, dir string) {
	if len(c.legacyParts) == 0 || ctx.Err() != nil || !insideParts(p.parts(t.ID), dir) ||
		p.ownedParts(t.ID) != nil || storagePath(dir) != nil {
		return
	}
	for _, part := range c.legacyParts {
		src, dst := filepath.Join(dir, part.oldName), filepath.Join(dir, part.name)
		info, err := os.Lstat(src)
		if err != nil || storageLink(info) || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() >= part.size {
			continue
		}
		if _, err := os.Lstat(dst); os.IsNotExist(err) {
			_ = moveMedia(ctx, src, dst, nil)
		}
	}
}

// 工具完成一轨时会将 .part 变为 <文件名>.f<格式号>.mp4。工具改变命名规则、
// 路径或身份不符、体积和时长均未知时都回退到正常下载，不把未验证的字节带到另一线路。
func (v *biliRetryVideo) reuse(ctx context.Context, p locations, t task, from, to string) int64 {
	if v == nil || from == "" || from == to || v.size <= 0 && v.duration <= 0 || p.ownedParts(t.ID) != nil ||
		filepath.Dir(from) != filepath.Dir(to) || !insideParts(p.parts(t.ID), from) || storagePath(from) != nil || storagePath(to) != nil {
		return 0
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return 0
	}
	var name string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".f"+v.id+".mp4") {
			continue
		}
		if name != "" {
			return 0
		}
		name = entry.Name()
	}
	if name == "" {
		return 0
	}
	info, err := outputInfo(from, name)
	if err != nil || v.size > 0 && info.Size != v.size {
		return 0
	}
	src, dst := filepath.Join(from, name), filepath.Join(to, name)
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		return 0
	}
	m, ok := readMedia(ctx, p, src, "mov")
	if !ok || v.duration > 0 && !durationMatches(m.Format.Duration, v.duration) {
		return 0
	}
	h, codec, _ := m.tracks(v.duration, v.width, v.height)
	if h == 0 || v.codec != "" && codec != v.codec || ctx.Err() != nil {
		return 0
	}
	if current, err := outputInfo(from, name); err != nil || current != info {
		return 0
	}
	if os.MkdirAll(to, 0700) != nil || storagePath(to) != nil || moveMedia(ctx, src, dst, nil) != nil {
		return 0
	}
	return info.Size
}

func insideParts(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

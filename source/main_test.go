package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 核对消息长度按 UTF-8 字节数计算，并确认读取前会拒绝超过大小上限的消息。
func TestFrames(t *testing.T) {
	var buf bytes.Buffer
	want := request{Action: "start", URLs: []string{"https://example.test/链接"}}
	body, _ := json.Marshal(want)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(body)))
	buf.Write(body)
	got, err := readMessage(&buf)
	if err != nil || got.Action != want.Action || got.URLs[0] != want.URLs[0] {
		t.Fatal(got, err)
	}
	_ = binary.Write(&buf, binary.LittleEndian, uint32(maxFrame+1))
	if _, err := readMessage(&buf); err == nil {
		t.Fatal("oversize accepted")
	}
	if err := writeMessage(&buf, view{Status: "done", Completed: 40, Message: "完成"}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if len(data)-4 != int(binary.LittleEndian.Uint32(data)) || !json.Valid(data[4:]) {
		t.Fatal("invalid UTF-8 frame")
	}
}

// 校验地址协议、控制字符和嵌入的账号信息，确保本地组件也能拒绝绕过界面校验的输入。
func TestLinks(t *testing.T) {
	if !validLinks([]string{"https://example.test/playlist?page=5&lang=zh", "http://localhost:8888/clip.mp4"}) {
		t.Fatal("urls")
	}
	for _, s := range []string{"", "file:///etc/hosts", "--exec", "https://test.example/\n--new", "https://user:pwd@example.org/", "http://", "ftp://example.org/"} {
		if validLinks([]string{s}) {
			t.Errorf("accepted %q", s)
		}
	}
}

// 用独立临时目录检查任务恢复和同名文件隔离，清理过程不得触及成品媒体。
func TestTemporaryState(t *testing.T) {
	root := t.TempDir()
	p := locations{filepath.Join(root, "Downloads"), filepath.Join(root, "Local", "YQ", stateDirectory, "active"), root}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	task := newTask([]string{"https://video.example/clip.mp4", "https://cdn.example/clip.mp4"})
	if err := p.save(task); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareParts(task.ID); err != nil {
		t.Fatal(err)
	}
	task.Finished[0] = true
	if err := p.save(task); err != nil {
		t.Fatal(err)
	}
	if got, err := p.load(); err != nil || got.ID != task.ID || !got.Finished[0] || got.Finished[1] {
		t.Fatal("checkpoint")
	}
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(p.archive(task.ID, i), []byte("generic clip\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if p.count(task.ID) != 2 {
		t.Fatal("same basename collision")
	}
	if err := os.MkdirAll(p.out(task), 0755); err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(p.out(task), "sample.mp4")
	if err := os.WriteFile(media, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	unsafe := p
	unsafe.work = p.out(task)
	if unsafe.cleanup() == nil {
		t.Fatal("cleanup accepted media path")
	}
	if err := p.cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, e := os.Stat(p.work); !os.IsNotExist(e) {
		t.Fatal("state left behind")
	}
	if mediaCount(p.out(task)) != 1 {
		t.Fatal("media removed")
	}
}

// 收到当前媒体片段的传输进度不能判定整批完成，后面还可能有音轨或合并步骤。
func TestTransferIsNotBatchCompletion(t *testing.T) {
	v := view{Links: 1}
	archive := filepath.Join(t.TempDir(), "01.ids")
	if !line("VB:B\t40\tNA\t\"测试标题\"", &v, archive) || v.Total != 40 || v.Title != "测试标题" {
		t.Fatal(v)
	}
	if !line("VB:P\tfinished\t4096\t4096\tNA\t1024\t0", &v, archive) || v.Status != "merging" || v.Completed != 0 {
		t.Fatal(v)
	}
}

// 从选择目录到恢复旧任务核对路径归属。更改偏好不应移动现有任务，清理任务不应清掉目录设置。
func TestFolderPreferenceAndResume(t *testing.T) {
	base := t.TempDir()
	p := locations{filepath.Join(base, "Downloads"), filepath.Join(base, "YQ", stateDirectory, "active"), base}
	if got, err := p.loadRoot(); err != nil || got != p.root {
		t.Fatal("missing default", err)
	}
	selected := filepath.Join(base, "视频 收藏")
	if err := os.Mkdir(selected, 0755); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(selected); err != nil {
		t.Fatal(err)
	}
	if got, err := p.loadRoot(); err != nil || got != selected {
		t.Fatal("selection not persisted", err)
	}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	batch := newTask([]string{"https://example.test/video.mp4"})
	// 旧检查点没有保存根目录字段，即便现在已有新偏好，也应沿用原来的默认位置。
	if err := p.save(batch); err != nil {
		t.Fatal(err)
	}
	if got, err := p.load(); err != nil || p.out(got) != filepath.Join(p.root, batch.ID) {
		t.Fatal("legacy checkpoint moved", err)
	}
	batch.Root = selected
	if err := p.save(batch); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(p.root); err != nil {
		t.Fatal(err)
	}
	if got, err := p.loadRoot(); err != nil || got != p.root {
		t.Fatal("reset failed", err)
	}
	if got, err := p.load(); err != nil || p.out(got) != filepath.Join(selected, batch.ID) {
		t.Fatal("resume changed destination", err)
	}
	if err := p.saveRoot(selected); err != nil {
		t.Fatal(err)
	}
	if err := p.cleanup(); err != nil {
		t.Fatal(err)
	}
	if got, err := p.loadRoot(); err != nil || got != selected {
		t.Fatal("cleanup cleared selection", err)
	}
}

// 拒绝无效或不可达的自选位置，失败时既不擅自重建目录，也不覆盖上次选择。
func TestInvalidDestinations(t *testing.T) {
	base := t.TempDir()
	p := locations{filepath.Join(base, "Downloads"), filepath.Join(base, "YQ", stateDirectory, "active"), base}
	parts := filepath.Join(p.temp(), "01")
	if err := os.MkdirAll(parts, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(base); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(base, "missing")
	for _, path := range []string{"", "relative", missing, p.work, p.temp(), parts, p.preference()} {
		if err := p.saveRoot(path); err == nil {
			t.Errorf("accepted invalid folder %q", path)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("unavailable custom folder recreated")
	}
	if got, err := p.loadRoot(); err != nil || got != base {
		t.Fatal("invalid selection changed preference", err)
	}
}

// 仅做路径判断，不访问设备或远程共享。规范路径与相邻目录仍然可选。
func TestRejectAmbiguousWindowsDestination(t *testing.T) {
	p, _ := parallelFixture(t)
	for _, root := range []string{p.temp() + ".", p.temp() + " " + `\video`, filepath.Dir(p.work) + ".",
		`\\?\D:\YQ_Downloads\.temp`, `\\.\D:\videos`, `D:\videos:extra`, `D:\videos\CON`, `D:\media\AUX.txt`} {
		if p.safeRoot(root) {
			t.Errorf("accepted ambiguous destination %q", root)
		}
	}
	for _, root := range []string{p.root, p.temp() + "-videos", `D:\`, `D:\节目 2026\第二季`, `\\media.example\share\videos`} {
		if !p.safeRoot(root) {
			t.Errorf("invalidated normal destination %q", root)
		}
	}
}

// 检查标题、缩略图等展示信息能正确读入，异常地址和上一个视频的字段不会残留。
func TestPreviewFields(t *testing.T) {
	var v view
	setPreview(&v, `{"thumbnail":"https://cdn.example/cover.jpg","duration_string":"15:39","protocol":"m3u8_native","ext":"mp4"}`)
	if v.Thumbnail != "https://cdn.example/cover.jpg" || v.Format != "M3U8" || v.Duration != "15:39" {
		t.Fatal("missing preview fields")
	}
	setPreview(&v, `{"thumbnail":"file:///private","protocol":"https","ext":"mp4","duration_string":"unknown"}`)
	if v.Thumbnail != "" || v.Duration != "" || v.Format != "MP4" {
		t.Fatal("invalid thumbnail or stale preview")
	}
}

// 分别核对下载参数、原始输入和展开后的结果上限，避免把两种数量限制混用。
func TestBatchLimits(t *testing.T) {
	if !validOptions(1, "720") || !validOptions(8, "1080") || !validOptions(5, "best") ||
		validOptions(-1, "best") || validOptions(9, "best") || validOptions(5, "other") {
		t.Fatal("unexpected download options")
	}
	urls := make([]string, maxExpandedLinks+1)
	for i := range urls {
		urls[i] = "https://example.test/video"
	}
	if !validLinks(urls[:50]) || validLinks(urls[:51]) || !validQueue(urls[:maxExpandedLinks]) || validQueue(urls) {
		t.Fatal("input and resolved list limits")
	}
}

// count 只统计属于本任务的普通 .ids 文件，目录无效或不可访问时按零处理。
func (p locations) count(id string) int {
	if p.ownedParts(id) != nil {
		return 0
	}
	dir := p.parts(id)
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, item := range entries {
		if !item.IsDir() && filepath.Ext(item.Name()) == ".ids" {
			if info, err := item.Info(); err == nil && !storageLink(info) {
				n += archiveCount(filepath.Join(dir, item.Name()))
			}
		}
	}
	return n
}

// mediaCount 用于检查目录内容。任务结算由 verifiedCount 按每一项的文件清单决定。
func mediaCount(path string) int {
	entries, _ := os.ReadDir(path)
	count := 0
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if savedMedia(ext) {
			if info, err := entry.Info(); err == nil && info.Size() > 0 {
				count++
			}
		}
	}
	return count
}

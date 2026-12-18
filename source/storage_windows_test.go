package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// 格式正确的 JSON 也可能带有过大的空白尾部。大小应在读取内容之前按记录类型判断。
func TestStateReadLimits(t *testing.T) {
	p, b := parallelFixture(t)
	if os.MkdirAll(p.work, 0700) != nil || p.prepareParts(b.ID) != nil {
		t.Fatal("prepare")
	}
	write := func(name string, value any, padding int) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil || os.WriteFile(name, append(data, bytes.Repeat([]byte(" "), padding)...), 0600) != nil {
			t.Fatal("could not prepare padded JSON")
		}
	}
	write(p.preference(), "", 256<<10)
	if _, err := p.loadRoot(); err == nil {
		t.Error("oversized folder preference")
	}
	owner := strings.Repeat("a", 32)
	write(filepath.Join(filepath.Dir(p.work), "legacy-profile.json"), owner, 4096)
	if _, err := p.claimLegacy(owner, p.work+"-"+owner); err == nil {
		t.Error("oversized legacy profile")
	}
	write(p.receipt(b.ID, 0), []savedOutput{{Name: "a.mp4", Size: 1}}, 4<<20)
	if _, err := p.readOutputs(b, 0); err == nil {
		t.Error("oversized output list")
	}
	// 该上限仍需容纳一千条接近 8192 字节、含转义参数的旧记录。
	full := newTask(make([]string, maxExpandedLinks))
	full.Expanded = true
	for i := range full.URLs {
		full.URLs[i] = "https://example.test/clip.mp4?" + strings.Repeat("&", 8150)
	}
	if err := p.save(full); err != nil {
		t.Fatal(err)
	}
	if got, err := p.load(); err != nil || !slices.Equal(got.URLs, full.URLs) {
		t.Fatal("existing long queue was not recoverable", err)
	}
}

func TestTaskCannotReadSharedRecord(t *testing.T) {
	p, b := parallelFixture(t)
	if os.MkdirAll(p.work, 0700) != nil || p.save(b) != nil {
		t.Fatal("prepare")
	}
	if err := os.Link(filepath.Join(p.work, "task.json"), filepath.Join(p.bin, "another-profile.json")); err != nil {
		t.Skip("hard links unavailable", err)
	}
	if _, err := p.load(); err == nil {
		t.Fatal("read a shared task record")
	}
}

// 模拟不同 Windows 用户共用临时根目录，核对各自的任务路径、偏好和清理范围互不干扰。
func TestSeparateUserStateAndSharedTemp(t *testing.T) {
	p, b := parallelFixture(t)
	custom := filepath.Join(p.bin, "视频 收藏")
	if err := os.Mkdir(custom, 0755); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(custom); err != nil {
		t.Fatal(err)
	}
	if p.preference() != filepath.Join(p.bin, "YQ", "VideoBatch", "folder.json") {
		t.Fatal("wrong preference path")
	}
	b.Root = custom
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.save(b); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareParts(b.ID); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p.parts(b.ID)) != filepath.Join(p.root, ".temp") {
		t.Fatal("custom save path redirected resume data")
	}
	if p.parts(newTask(nil).ID) == p.parts(b.ID) {
		t.Fatal("shared batch data")
	}
	other := p
	other.work = filepath.Join(p.bin, "Other", "YQ", stateDirectory, "active")
	if other.parts(b.ID) == p.parts(b.ID) {
		t.Fatal("users share a temporary directory")
	}
	if err := other.prepareParts(b.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other.archive(b.ID, 0), []byte("other-user\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(p.temp(), "keep.part")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.archive(b.ID, 0), []byte("clip\n"), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := p.load()
	if err != nil || p.count(recovered.ID) != 1 || p.out(recovered) != filepath.Join(custom, b.ID) {
		t.Fatal("invalid checkpoint", err)
	}
	args := downloadArgs(p, recovered, 0)
	if !slices.Contains(args, "temp:"+filepath.Join(p.parts(b.ID), "01")) || !slices.Contains(args, p.archive(b.ID, 0)) ||
		!slices.Contains(args, "home:"+filepath.Join(custom, b.ID)) {
		t.Fatal("bad resume arguments", args)
	}
	files, err := os.ReadDir(p.work)
	if err != nil || len(files) != 1 || files[0].Name() != "task.json" {
		t.Fatal("temporary data leaked into state folder", err)
	}
	if err := p.prepareParts(b.ID); err != nil || p.count(b.ID) != 1 {
		t.Fatal("resume lost index", err)
	}
	if err := p.cleanup(); err != nil {
		t.Fatal(err)
	}
	if err := p.cleanup(); err != nil {
		t.Fatal("cleanup is not idempotent", err)
	}
	if _, err := os.Stat(p.parts(b.ID)); !os.IsNotExist(err) {
		t.Fatal("batch directory left behind")
	}
	for _, n := range []string{p.preference(), sentinel, other.archive(b.ID, 0)} {
		if _, err := os.Stat(n); err != nil {
			t.Fatal("lost unrelated data", err)
		}
	}
}

// 预先创建没有归属标记的临时目录，程序既不能接管也不能清掉其中的文件。
func TestRefuseUnownedTemp(t *testing.T) {
	p, b := parallelFixture(t)
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.save(b); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.parts(b.ID), 0700); err != nil {
		t.Fatal(err)
	}
	existing := p.archive(b.ID, 0)
	if err := os.WriteFile(existing, []byte("other\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if p.prepareParts(b.ID) == nil || p.cleanup() == nil || p.count(b.ID) != 0 {
		t.Fatal("adopted a preexisting directory")
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "other\n" {
		t.Fatal("unrelated file was removed")
	}
	if err := p.prepareParts(".."); err == nil {
		t.Fatal("accepted unsafe task ID")
	}
}

// 构造目录重定向，逐层核对工作区、临时根目录和单项子目录均不会被借用来操作外部路径。
func TestStoreRejectsRedirectedDirectories(t *testing.T) {
	p, b := parallelFixture(t)
	outside := filepath.Join(p.bin, "unrelated")
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatal(err)
	}
	makeRedirect := func(name string) {
		t.Helper()
		if os.Symlink(outside, name) == nil {
			return
		}
		// 用普通 Windows 账号即可创建的 NTFS 目录联接模拟重定向。
		// 测试不需要开发者模式或创建符号链接的特权。
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command",
			"$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path $env:YQ_TEST_LINK -Target $env:YQ_TEST_TARGET | Out-Null")
		cmd.Env = append(os.Environ(), "YQ_TEST_LINK="+name, "YQ_TEST_TARGET="+outside)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("directory links unavailable: %v %s", err, output)
		}
	}
	makeRedirect(filepath.Join(p.bin, "YQ"))
	if p.checkWork() == nil || p.saveRoot(p.root) == nil || p.cleanup() == nil {
		t.Fatal("accepted redirection into user data")
	}
	if err := os.MkdirAll(p.root, 0755); err != nil {
		t.Fatal(err)
	}
	makeRedirect(p.temp())
	if p.prepareTemp() == nil || p.prepareParts(b.ID) == nil {
		t.Fatal("accepted redirected temp directory")
	}
	// 即使批次目录已经通过检查，内部单项也可能被替换为目录联接。
	// 单项删除、续传与整批清理都不能沿联接影响其他目录。
	q, c := parallelFixture(t)
	if err := os.MkdirAll(q.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := q.save(c); err != nil {
		t.Fatal(err)
	}
	if err := q.prepareParts(c.ID); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outside, "video.mp4")
	if err := os.WriteFile(sentinel, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	redirect := filepath.Join(q.parts(c.ID), "01")
	makeRedirect(redirect)
	if !c.remove(q, 0) {
		t.Fatal("failed to mark slot removed")
	}
	q.clearInput(c, 0)
	if q.prepareParts(c.ID) == nil || q.cleanup() == nil {
		t.Fatal("followed a directory redirect inside a batch")
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "safe" {
		t.Fatal("unrelated data affected")
	}
}

// 用硬链接模拟任务文件与用户文件共享底层数据，核对写入进度和清理后原文件内容未被破坏。
func TestCheckpointDoesNotFollowHardLink(t *testing.T) {
	p, b := parallelFixture(t)
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(p.bin, "unrelated.mp4")
	if err := os.WriteFile(file, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(p.work, "task.json.tmp")); err != nil {
		t.Skip("hard links unavailable", err)
	}
	if err := p.save(b); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "saved" {
		t.Fatal("checkpoint damaged unrelated file")
	}
	if err := p.cleanup(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "saved" {
		t.Fatal("cleanup damaged unrelated file")
	}
}

// 目录标记只证明批次归属。启动外部工具前还需核对分片与索引是否与其他文件共用内容。
func TestResumeRejectsSharedFiles(t *testing.T) {
	for _, name := range []string{"01.ids", "01/clip.mp4.part", "01/ready/clip.mp4", "01/line/video.m4s"} {
		t.Run(name, func(t *testing.T) {
			p, b := parallelFixture(t)
			if err := p.prepareParts(b.ID); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(p.bin, "keep.dat")
			if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
				t.Fatal(err)
			}
			part := filepath.Join(p.parts(b.ID), name)
			if err := os.MkdirAll(filepath.Dir(part), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(outside, part); err != nil {
				t.Skip("hard links unavailable", err)
			}
			if p.prepareParts(b.ID) == nil {
				t.Error("accepted a shared file for resume")
			}
			if _, err := p.prepareOutput(b, 0); err == nil {
				t.Error("accepted a shared file at item start")
			}
			if got, err := os.ReadFile(outside); err != nil || string(got) != "unchanged" {
				t.Fatal("unrelated data changed")
			}
		})
	}
}

// 正在等待播放查询或切换线路时，先前检查过的文件可能被换掉。测试目录里不放任何下载工具。
func TestCheckFilesAgainBeforeToolStart(t *testing.T) {
	for _, name := range []string{"01.ids", "01/clip.part", "01/ready/clip.mp4"} {
		t.Run(name, func(t *testing.T) {
			p, b := parallelFixture(t)
			if err := p.prepareParts(b.ID); err != nil {
				t.Fatal(err)
			}
			if ready, err := p.prepareOutput(b, 0); err != nil || ready {
				t.Fatal("initial checks")
			}
			outside := filepath.Join(p.bin, "keep.dat")
			part := filepath.Join(p.parts(b.ID), name)
			if os.WriteFile(outside, []byte("keep"), 0600) != nil || os.MkdirAll(filepath.Dir(part), 0700) != nil {
				t.Fatal("test data")
			}
			if err := os.Link(outside, part); err != nil {
				t.Skip("hard links unavailable", err)
			}
			var status view
			err := runDownloadCommand(t.Context(), p, b, 0, &status, func(view) {}, downloadCommand{})
			if err == nil || status.Message != outputMissing {
				t.Fatalf("tool start was not blocked by storage validation: %v", err)
			}
		})
	}
}

func TestInvalidArchivesAreNotPartialSuccess(t *testing.T) {
	p, b := parallelFixture(t)
	if err := p.prepareParts(b.ID); err != nil {
		t.Fatal(err)
	}
	name := p.archive(b.ID, 0)
	if err := os.WriteFile(name, []byte("first\n"+strings.Repeat("X", 128<<10)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := archiveCount(name); got != 0 {
		t.Errorf("counted a partial record as %d", got)
	}
	if err := os.Truncate(name, (16<<20)+1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.prepareOutput(b, 0); err == nil {
		t.Error("accepted oversized download archive")
	}
}

// 部分用户把安装目录或下载位置放在多层中文路径下。增加句柄核验后仍应支持原有的长路径。
func TestPrivateFilesOnLongWindowsPaths(t *testing.T) {
	dir := t.TempDir()
	for len([]rune(dir)) < 280 {
		dir = filepath.Join(dir, strings.Repeat("长目录", 12))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "任务记录.json")
	if err := os.WriteFile(name, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := readStateFile(name, 10); err != nil || string(data) != "data" {
		t.Fatal("private read failed", err)
	}
	f, err := openPiece(filepath.Join(dir, "分片.part"), 0)
	if err != nil {
		t.Fatal("private write failed", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

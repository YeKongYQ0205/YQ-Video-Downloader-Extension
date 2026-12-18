package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// 用内存映射模拟当前用户注册表，覆盖键不可写和其他目录已有安装的情况，全程不修改真实注册表。
type fakeHostKeys struct {
	values map[string]string
	fail   string
}

// 测试读取与实际读取都用空串表示尚未注册的主机。
func (r fakeHostKeys) read(path string) (string, error) { return r.values[path], nil }

// 替身同样检查原值，允许在指定路径注入失败，验证部分写入后的回滚。
func (r fakeHostKeys) replace(path, before, after string) error {
	if path == r.fail || before != r.values[path] {
		return errors.New("registration write failed")
	}
	if after == "" {
		delete(r.values, path)
	} else {
		r.values[path] = after
	}
	return nil
}

// 在测试临时目录准备安装环境，每个用例使用独立的注册表替身和主机清单。
func setupFixture(t *testing.T) (locations, fakeHostKeys) {
	t.Helper()
	root := t.TempDir()
	p := locations{filepath.Join(root, "视频"), filepath.Join(root, "Local", "YQ", stateDirectory, "active"), filepath.Join(root, "文件 空格", "native")}
	if err := os.MkdirAll(p.bin, 0700); err != nil {
		t.Fatal(err)
	}
	return p, fakeHostKeys{values: make(map[string]string)}
}

// 只接受明确的文件不存在错误，不能把无权访问或文件占用误判为清理成功。
func assertMissing(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("expected removed %s, got %v", path, err)
		}
	}
}

// 检查旧名称迁移、重复安装与重复卸载。清理仅针对本目录的组件和未完成数据，保存的视频应保留。
func TestSetupUpgradeAndCleanUninstall(t *testing.T) {
	p, r := setupFixture(t)
	old := filepath.Join(p.bin, legacyHost+".json")
	current := filepath.Join(p.bin, appName+".json")
	if err := os.WriteFile(old, p.hostManifest(legacyHost), 0600); err != nil {
		t.Fatal(err)
	}
	r.values[browserHosts[0]+legacyHost] = old
	other := filepath.Join(t.TempDir(), legacyHost+".json")
	r.values[browserHosts[1]+legacyHost] = other
	if err := p.configureHosts(r, true); err != nil {
		t.Fatal(err)
	}
	if err := p.configureHosts(r, true); err != nil {
		t.Fatal("reinstall", err)
	}
	if _, ok := r.values[browserHosts[0]+legacyHost]; ok {
		t.Fatal("legacy key remains")
	}
	assertMissing(t, old)
	for _, path := range browserHosts {
		if r.values[path+appName] != current {
			t.Fatal("bad browser registration")
		}
	}
	data, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name, Path, Type string
		Origins          []string `json:"allowed_origins"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.Name != appName || m.Type != "stdio" || m.Path != filepath.Join(p.bin, "VideoBatch.exe") || len(m.Origins) != 1 || m.Origins[0] != origin {
		t.Fatal("unexpected native manifest")
	}

	if err := p.prepareTemp(); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(p.root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	task := newTask([]string{"https://example.test/video"})
	if err := p.save(task); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareParts(task.ID); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(p.root, "saved.mp4")
	if err := os.WriteFile(video, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.configureHosts(r, false); err != nil {
		t.Fatal("uninstall", err)
	}
	if err := p.configureHosts(r, false); err != nil {
		t.Fatal("repeat uninstall", err)
	}
	if len(r.values) != 1 || r.values[browserHosts[1]+legacyHost] != other {
		t.Fatal("other installation modified")
	}
	assertMissing(t, current, p.work, p.preference(), filepath.Dir(filepath.Dir(p.work)), p.temp())
	if got, err := os.ReadFile(video); err != nil || string(got) != "video" {
		t.Fatal("saved media lost")
	}
}

// 模拟部分注册成功后遇到写入错误，检查此前更改的注册值和主机清单是否恢复。
func TestSetupRegistrationRollback(t *testing.T) {
	p, r := setupFixture(t)
	old := filepath.Join(p.bin, legacyHost+".json")
	if err := os.WriteFile(old, p.hostManifest(legacyHost), 0600); err != nil {
		t.Fatal(err)
	}
	r.values[browserHosts[0]+legacyHost] = old
	before := maps.Clone(r.values)
	for _, failure := range []string{browserHosts[1] + appName, browserHosts[0] + legacyHost} {
		r.fail = failure
		if err := p.configureHosts(r, true); err == nil {
			t.Fatal("failure not reported")
		}
		if !maps.Equal(before, r.values) {
			t.Fatal("partial registry change")
		}
		if _, err := os.Stat(old); err != nil {
			t.Fatal("legacy host lost")
		}
		assertMissing(t, filepath.Join(p.bin, appName+".json"))
	}
}

// 另一个安装目录仍使用同一组设置时，当前副本不能接管注册或移除共享数据。
func TestSetupProtectSharedData(t *testing.T) {
	p, r := setupFixture(t)
	if err := p.configureHosts(r, true); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), appName+".json")
	if err := os.WriteFile(other, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	r.values[browserHosts[0]+appName] = other
	if err := p.saveRoot(p.root); err != nil {
		t.Fatal(err)
	}
	if err := p.configureHosts(r, true); err == nil {
		t.Fatal("replaced other installation")
	}
	if err := p.configureHosts(r, false); err != nil {
		t.Fatal(err)
	}
	if r.values[browserHosts[0]+appName] != other || len(r.values) != 1 {
		t.Fatal("removed other copy")
	}
	if _, err := os.Stat(p.preference()); err != nil {
		t.Fatal("removed shared settings")
	}
}

// 在清理路径旁放入无关文件，卸载后逐一确认它们仍然存在。
func TestSetupKeepUnrelatedFiles(t *testing.T) {
	p, r := setupFixture(t)
	if err := p.configureHosts(r, true); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareTemp(); err != nil {
		t.Fatal(err)
	}
	if err := p.saveRoot(p.root); err != nil {
		t.Fatal(err)
	}
	keep := []string{filepath.Join(p.temp(), "other.part"), filepath.Join(filepath.Dir(p.work), "notes.txt"), filepath.Join(p.bin, legacyHost+".json")}
	for _, f := range keep {
		if err := os.WriteFile(f, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.configureHosts(r, false); err != nil {
		t.Fatal(err)
	}
	for _, f := range keep {
		if got, err := os.ReadFile(f); err != nil || string(got) != "keep" {
			t.Error("lost unrelated file", f)
		}
	}
	assertMissing(t, p.preference(), filepath.Join(p.bin, appName+".json"))
}

// 与构建脚本写入 Windows 资源的版本对照，防止公开请求继续使用旧版标识。
func TestAppVersionMatchesExtension(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "extension", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct{ Version string }
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Version != appVersion {
		t.Fatalf("extension %q, native %q", spec.Version, appVersion)
	}
}

// 构建传入了下载工具目录时，使用安装程序相同的内容校验，避免测试和安装使用不同工具。
func TestBundledToolHashes(t *testing.T) {
	bin := os.Getenv("VB_BIN")
	if bin == "" {
		t.Skip("set VB_BIN to check the release tools")
	}
	if err := verifyTools(bin); err != nil {
		t.Fatal(err)
	}
}

// 安装前校验配套扩展的固定标识和下载工具完整性，防止误用来自其他版本的文件。
func TestSetupValidateExtension(t *testing.T) {
	if err := verifyExtension(filepath.Join("..", "extension")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"key":"YWJj","permissions":["nativeMessaging"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyExtension(dir); err == nil {
		t.Fatal("accepted mismatched extension identity")
	}
	if err := verifyTools(dir); err == nil {
		t.Fatal("accepted missing download tools")
	}
}

// 检查可写性探针不留下临时文件，目标路径被普通文件占用时应拒绝安装。
func TestSetupCheckDirectories(t *testing.T) {
	p, _ := setupFixture(t)
	if err := p.checkInstallDirs(); err != nil {
		t.Fatal(err)
	}
	if err := p.checkInstallDirs(); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, p.work, p.preference())
	for _, path := range []string{p.temp(), filepath.Dir(p.work)} {
		if contents, err := os.ReadDir(path); err != nil || len(contents) > 0 {
			t.Fatal("check left unexpected files", path, err)
		}
	}
	if err := os.MkdirAll(p.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.checkInstallDirs(); err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadDir(p.work); err != nil || len(contents) > 0 {
		t.Fatal("unexpected probe file", err)
	}
	p.root = filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(p.root, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.checkInstallDirs(); err == nil {
		t.Fatal("installed into a regular file")
	}
}

// 模拟整个安装包移动后的路径修复，既验证成功更新，也验证失败时保留原配置。
func TestSetupMovedCopy(t *testing.T) {
	p, r := setupFixture(t)
	other := p
	other.bin = filepath.Join(t.TempDir(), "moved")
	old := other.hostManifest(appName)
	current := filepath.Join(p.bin, appName+".json")
	if err := os.WriteFile(current, old, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range browserHosts {
		r.values[path+appName] = filepath.Join(other.bin, appName+".json")
	}
	before := maps.Clone(r.values)
	r.fail = browserHosts[1] + appName
	if err := p.configureHosts(r, true); err == nil {
		t.Fatal("expected register failure")
	}
	if data, err := os.ReadFile(current); err != nil || string(data) != string(old) || !maps.Equal(before, r.values) {
		t.Fatal("lost original settings following a failed move")
	}
	r.fail = ""
	if err := p.configureHosts(r, true); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(current); err != nil || string(data) != string(p.hostManifest(appName)) {
		t.Fatal("old executable path after move")
	}
	for _, path := range browserHosts {
		if r.values[path+appName] != current {
			t.Fatal("registry still points to the missing old folder")
		}
	}
}

// 数据目录归属异常时卸载须中止，已改动的注册值与清单应恢复，未知目录不能被清理。
func TestSetupUninstallRestoresRegistrationOnInvalidState(t *testing.T) {
	p, r := setupFixture(t)
	if err := p.checkInstallDirs(); err != nil {
		t.Fatal(err)
	}
	if err := p.configureHosts(r, true); err != nil {
		t.Fatal(err)
	}
	before := maps.Clone(r.values)
	if err := os.Mkdir(p.preference(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.configureHosts(r, false); err == nil {
		t.Fatal("uninstalled over unknown folder")
	}
	if !maps.Equal(before, r.values) {
		t.Fatal("uninstall did not roll back keys")
	}
	if _, err := os.Stat(filepath.Join(p.bin, appName+".json")); err != nil {
		t.Fatal("lost host manifest")
	}
	if _, err := os.Stat(p.preference()); err != nil {
		t.Fatal("lost unrelated directory")
	}
}

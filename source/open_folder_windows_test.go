package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestOpenFolderRejectsNonDirectories(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "video.txt")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".", filepath.Join(base, "missing"), file} {
		if err := openFolder(path, 0); err == nil {
			t.Errorf("unexpectedly opened %q", path)
		}
	}
}

// tests/open-folder.ps1 和 tests/picker.ps1 在独立目录中用真实消息循环测试打开、选择和还原位置。
func TestOpenFolderSession(t *testing.T) {
	raw := os.Getenv("YQ_TEST_FOLDER_OWNER")
	if raw == "" {
		t.Skip("由 tests/open-folder.ps1 或 tests/picker.ps1 启动")
	}
	owner, err := strconv.ParseUint(raw, 10, strconv.IntSize)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	session(locations{
		root: filepath.Join(base, "YQ 测试 #1"),
		work: filepath.Join(base, "YQ", stateDirectory, "active"),
	}, uintptr(owner), downloadHistory{})
}

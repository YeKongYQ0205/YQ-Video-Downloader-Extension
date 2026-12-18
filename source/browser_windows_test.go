package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 核对默认成品位置与当前 Windows 用户的状态目录，防止把临时数据混入安装目录。
func TestExtensionLocations(t *testing.T) {
	p, err := dirs()
	if err != nil {
		t.Fatal(err)
	}
	if p.root != `D:\YQ_Downloads` {
		t.Fatal("unexpected default folder")
	}
	expected := filepath.Join(os.Getenv("LOCALAPPDATA"), "YQ", "VideoBatch")
	if p.preference() != filepath.Join(expected, "folder.json") ||
		p.work != filepath.Join(expected, "active") {
		t.Error("wrong user state directory")
	}
}

// 校验扩展来源与父窗口参数的组合，防止把无关命令行当作浏览器本地通信请求。
func TestNativeOriginAndParent(t *testing.T) {
	for _, c := range []struct {
		args   []string
		handle uintptr
		ok     bool
	}{
		{nil, 0, false},
		{[]string{"chrome-extension://another-extension/"}, 0, false},
		{[]string{origin, "--parent-window=0"}, 0, true},
		{[]string{origin, "--parent-window=3000023234"}, 3000023234, true},
		{[]string{origin, "--parent-window=-1"}, 0, false},
		{[]string{origin}, 0, true},
	} {
		owner, ok := browserWindow(c.args)
		if ok != c.ok || owner != c.handle {
			t.Error("incorrect native origin/owner handling")
		}
	}
}

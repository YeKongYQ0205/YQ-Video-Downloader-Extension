package main

import "testing"

// 后台未传入父窗口时，同时核对窗口类与可执行文件名，兼容支持的浏览器并排除同类编辑器窗口。
func TestPickerBrowserWhenWorkerHasNoOwner(t *testing.T) {
	for _, tc := range []struct {
		class, path string
		want        bool
	}{
		{"Chrome_WidgetWin_1", "C:\\Browser\\chrome.exe", true},
		{"Chrome_WidgetWin_1", "C:\\Browser\\MSEdge.EXE", true},
		{"Chrome_WidgetWin_1", "D:\\Quetta\\Quetta.exe", true},
		{"Chrome_WidgetWin_1", "C:\\Editor\\Code.exe", false},
		{"Chrome_WidgetWin_1", "C:\\Browser\\otherchrome.exe", false},
		{"Chrome_WidgetWin_1", "", false},
		{"#32770", "C:\\Browser\\chrome.exe", false},
		{"", "C:\\Browser\\chrome.exe", false},
	} {
		if got := pickerBrowser(tc.class, tc.path); got != tc.want {
			t.Errorf("class %q image %q: owner allowed=%t, want %t", tc.class, tc.path, got, tc.want)
		}
	}
}

// 模拟弹窗关闭导致的句柄失效，确保选择框不会依附到用户刚切换过去的其他程序。
func TestClosedPickerOwnerIsNotReused(t *testing.T) {
	// 全部置位的整数用于构造无效窗口句柄，返回零即表示没有可用的父窗口。
	if got := pickerOwner(^uintptr(0)); got != 0 {
		t.Fatalf("invalid owner replaced by HWND %x", got)
	}
}

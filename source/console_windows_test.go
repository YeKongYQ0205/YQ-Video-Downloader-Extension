package main

import (
	"io"
	"strings"
	"testing"
)

// 确认必须是一整行 Y 或 y。空输入、其他单词和没有换行的残缺输入都按取消处理。
func TestUninstallRequiresExplicitConfirmation(t *testing.T) {
	for _, input := range []string{"", "y", "\r\n", "N\r\n", "yes\n", "invalid\n"} {
		if confirmUninstall(strings.NewReader(input), io.Discard) {
			t.Fatal("accepted invalid confirmation")
		}
	}
	for _, input := range []string{"Y\r\n", "y\n"} {
		if !confirmUninstall(strings.NewReader(input), io.Discard) {
			t.Fatal("rejected confirmation")
		}
	}
}

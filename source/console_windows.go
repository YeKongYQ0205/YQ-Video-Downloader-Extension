package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// attachSetupConsole 仅用于安装、更新和卸载。宿主以图形子系统构建，浏览器唤起时不会另开黑窗。
// 已有可用的标准输出时尊重调用者的重定向，否则尝试连接启动脚本所在的控制台。
func attachSetupConsole() {
	if _, err := os.Stdout.Stat(); err == nil {
		return
	}
	attached, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole").Call(0xffffffff)
	if attached == 0 {
		return
	}
	if output, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = output, output
	}
	// 只在原输入句柄不可用时改用控制台输入，保留已有的重定向和测试输入。
	if _, err := os.Stdin.Stat(); err != nil {
		if input, err := os.Open("CONIN$"); err == nil {
			os.Stdin = input
		}
	}
}

// confirmUninstall 先展示会清除和会保留的数据，只有读到完整一行且内容为 Y 或 y 才继续。
func confirmUninstall(in io.Reader, out io.Writer) bool {
	fmt.Fprintln(out, "YQ视频下载器  |  卸载浏览器组件")
	fmt.Fprintln(out, "请先在各浏览器中移除扩展。继续后将注销本目录的本地组件，")
	fmt.Fprintln(out, "清除当前 Windows 用户的保存位置偏好、各浏览器配置的下载记录、未完成任务和对应续传文件。")
	fmt.Fprintln(out, "已保存的视频、其他应用的数据及解压目录会保留。")
	fmt.Fprint(out, "确认卸载请输入 Y 并回车，直接回车取消。 ")
	line, err := bufio.NewReader(in).ReadString('\n')
	return err == nil && strings.EqualFold(strings.TrimSpace(line), "Y")
}

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// browserWindow 校验启动命令里的扩展来源，并解析浏览器传入的父窗口句柄。
// 未提供句柄时允许以 0 启动，格式错误或来源不符则拒绝进入消息循环。
func browserWindow(args []string) (uintptr, bool) {
	if len(args) < 1 || args[0] != origin {
		return 0, false
	}
	for _, arg := range args[1:] {
		if raw, ok := strings.CutPrefix(arg, "--parent-window="); ok {
			window, err := strconv.ParseUint(raw, 10, strconv.IntSize)
			return uintptr(window), err == nil
		}
	}
	return 0, true
}

// main 根据启动参数分流。安装和卸载使用控制台，日常下载使用浏览器消息管道。
func main() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "--install" || args[0] == "--uninstall") {
		attachSetupConsole()
		if args[0] == "--uninstall" && !confirmUninstall(os.Stdin, os.Stdout) {
			fmt.Println("已取消卸载。")
			return
		}
		if err := setup(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// 此后标准输出只能写入带长度前缀的消息，直接打印提示会使扩展读到无效数据。
	owner, ok := browserWindow(args)
	if !ok {
		return
	}
	blocked := func(message string) {
		_ = writeMessage(os.Stdout, view{Status: "blocked", Message: message})
	}
	p, err := dirs()
	if err != nil {
		blocked("无法访问本地任务目录，请检查当前用户的应用数据目录。")
		return
	}
	serveBrowser(p, owner)
}

// 下载工具通过检查后才向后台请求配置标识。等待回复期间不锁定任务或浏览器配置。
func serveBrowser(base locations, owner uintptr) {
	release, err := lockVerifiedTools(base.bin)
	if err != nil {
		_ = writeMessage(os.Stdout, view{Status: "blocked", Message: err.Error()})
		return
	}
	defer release()
	if writeMessage(os.Stdout, view{Status: "blocked", NeedsProfile: true, Message: "请在扩展管理页更新并重新加载 YQ 扩展。"}) != nil {
		return
	}
	req, err := readMessage(os.Stdin)
	if err != nil {
		return
	}
	if req.Action != "profile" || !profilePattern.MatchString(req.ID) {
		_ = writeMessage(os.Stdout, view{Status: "blocked", Message: "浏览器配置标识无效，请重新加载扩展。"})
		return
	}
	p, unlock, err := base.reserveProfile(req.ID, req.Incognito)
	if err != nil {
		message := "无法访问本浏览器的任务记录，请检查本地数据目录。"
		if errors.Is(err, errInUse) {
			message = "当前浏览器配置或安装程序正在使用下载组件。请稍后重新连接。"
		}
		_ = writeMessage(os.Stdout, view{Status: "blocked", Message: message})
		return
	}
	defer unlock()
	session(p, owner, p.history(req.ID, req.Incognito))
}

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// 兼容旧主机名称，迁移时只移除指向本目录的旧注册项。
const legacyHost = "io.dshgo.video_batch"

// 两个注册路径都从当前 Windows 用户的配置单元开始，安装无需写入系统级注册表。
var browserHosts = []string{
	"Software\\Google\\Chrome\\NativeMessagingHosts\\",
	"Software\\Microsoft\\Edge\\NativeMessagingHosts\\",
}

// 安装校验与每次连接共用同一组摘要。
func verifyTools(bin string) error {
	release, err := lockVerifiedTools(bin)
	if err == nil {
		release()
	}
	return err
}

// 核对通过后仍持有原文件的只读句柄，直到本次会话结束。多个配置可以同时读、执行。
// 浏览器端只显示固定提示和工具名，不能把系统错误中的安装路径传过去。
func lockVerifiedTools(bin string) (func(), error) {
	hashes := map[string]string{
		"yt-dlp.exe":  "4ecf269cf8d492df9a1e5c8b52658a2b531bb18cb7739045229707fa3d8c76b6",
		"ffmpeg.exe":  "547e92f1fd99e46b83e7580c7d7566f5a87e17801e243aad8bc5814eea2559bc",
		"ffprobe.exe": "d99b13cf2458ad67e646f5e0f2cfa6a6a725a938fab013ce59ba4de7109cda76",
	}
	if storagePath(bin) != nil {
		return nil, errors.New("本地组件目录不可用或经过重定向，请在普通文件夹内完整解压。")
	}
	files := make([]*os.File, 0, len(hashes))
	release := func() {
		for _, f := range files {
			f.Close()
		}
	}
	for name := range hashes {
		f, err := openPrivateFile(filepath.Join(bin, name), windows.GENERIC_READ, windows.OPEN_EXISTING)
		if err != nil {
			release()
			return nil, fmt.Errorf("无法安全读取 %s，请检查文件占用并完整解压安装包。", name)
		}
		files = append(files, f)
	}
	// 三个文件先全部上锁，再分别计算摘要。等待所有读取结束后才能交付会话或释放句柄。
	const maxTool = 256 << 20
	var checks sync.WaitGroup
	bad := make([]string, len(files))
	for i, f := range files {
		checks.Go(func() {
			name := filepath.Base(f.Name())
			h := sha256.New()
			n, err := io.Copy(h, io.LimitReader(f, maxTool+1))
			if err != nil || n > maxTool || hex.EncodeToString(h.Sum(nil)) != hashes[name] {
				bad[i] = name
			}
		})
	}
	checks.Wait()
	bad = slices.DeleteFunc(bad, func(name string) bool { return name == "" })
	if len(bad) > 0 {
		release()
		slices.Sort(bad)
		return nil, fmt.Errorf("%s 校验失败，请重新完整解压同一版本的安装包。", strings.Join(bad, "、"))
	}
	return release, nil
}

// verifyExtension 在写注册表前确认扩展能使用本地通信，并且双方的身份与主机名相符。
func verifyExtension(dir string) error {
	data, err := readStateFile(filepath.Join(dir, "manifest.json"), 256<<10)
	if err != nil {
		return fmt.Errorf("找不到扩展清单，请完整解压安装包。%w", err)
	}
	var spec struct {
		Key         string
		Permissions []string
	}
	if json.Unmarshal(data, &spec) != nil || !slices.Contains(spec.Permissions, "nativeMessaging") {
		return errors.New("扩展清单无效或缺少本地组件通信权限。")
	}
	// 将清单公钥的 SHA-256 前 16 字节拆成半字节，每个值映射到 a 到 p，组成固定扩展 ID。
	key, err := base64.StdEncoding.DecodeString(spec.Key)
	sum := sha256.Sum256(key)
	id := ""
	for _, b := range sum[:16] {
		id += string([]byte{'a' + b>>4, 'a' + (b & 15)})
	}
	if err != nil || id != extensionID {
		return errors.New("扩展标识与本地组件不一致，请重新解压完整安装包。")
	}
	worker, err := readStateFile(filepath.Join(dir, "worker.js"), 1<<20)
	if err != nil || !bytes.Contains(worker, []byte(appName)) {
		return errors.New("扩展与本地组件通信名称不一致，请使用同一版本的文件。")
	}
	return nil
}

// hostKeys 将注册表读写和安装决策分开，便于用内存替身测试失败回滚。
// 仅管理当前用户主机键的默认字符串值，同键的其他值和子键均保留。
type hostKeys interface {
	read(path string) (string, error)
	replace(path, before, after string) error
}

// currentUserKeys 将安装器需要的最小读写接口绑定到当前 Windows 用户的注册表。
type currentUserKeys struct{}

// defaultHost 把缺失的默认值视为空，遇到其他类型则报错，避免覆盖未知配置。
func defaultHost(k registry.Key) (string, error) {
	value, kind, err := k.GetStringValue("")
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err == nil && kind != registry.SZ {
		return "", registry.ErrUnexpectedType
	}
	return value, err
}

// read 以只读权限打开主机键。首次安装时键可能尚未创建，此时用空值表示没有既有注册。
func (currentUserKeys) read(path string) (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer key.Close()
	return defaultHost(key)
}

// replace 写入前重读默认值。若用户或另一个进程已修改它，本次操作停止。
func (currentUserKeys) replace(path, before, after string) error {
	const access = registry.QUERY_VALUE | registry.SET_VALUE
	var k registry.Key
	var err error
	existed := true
	if before == "" {
		k, existed, err = registry.CreateKey(registry.CURRENT_USER, path, access)
	} else {
		k, err = registry.OpenKey(registry.CURRENT_USER, path, access)
	}
	if err != nil {
		return err
	}
	defer k.Close()
	value, err := defaultHost(k)
	if err != nil {
		return err
	}
	if value != before {
		return errors.New("注册项已更改，请重试。")
	}
	if after != "" {
		err = k.SetStringValue("", after)
		if err != nil && !existed {
			if info, e := k.Stat(); e == nil && info.ValueCount == 0 && info.SubKeyCount == 0 {
				err = errors.Join(err, registry.DeleteKey(registry.CURRENT_USER, path))
			}
		}
		return err
	}
	info, err := k.Stat()
	if err != nil {
		return err
	}
	// 只有该默认值且没有子键时才能移除整个键，否则仅移除默认值。
	if info.ValueCount == 1 && info.SubKeyCount == 0 {
		return registry.DeleteKey(registry.CURRENT_USER, path)
	}
	return k.DeleteValue("")
}

// nativeManifest 是浏览器启动本地组件时读取的清单，安装时填入本机可执行文件的绝对路径。
type nativeManifest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Path        string   `json:"path"`
	Type        string   `json:"type"`
	Origins     []string `json:"allowed_origins"`
}

// hostManifest 只接受本扩展的来源，其他扩展不能通过此清单启动组件。
func (p locations) hostManifest(name string) []byte {
	body, _ := json.MarshalIndent(nativeManifest{name, "YQ视频下载器", filepath.Join(p.bin, "VideoBatch.exe"), "stdio", []string{origin}}, "", "  ")
	return body
}

// existingManifest 检查文件类型、尺寸、主机名和允许来源，防止误处理同名文件。
// 安装时允许修复移动目录后遗留的旧路径，卸载时还要确认程序位于当前目录。
func (p locations) existingManifest(name string, installing bool) ([]byte, error) {
	path := filepath.Join(p.bin, name+".json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().IsRegular() && !storageLink(info) && info.Size() < 64*1024 {
		data, err := readStateFile(path, 64<<10)
		if err != nil {
			return nil, err
		}
		var m nativeManifest
		if json.Unmarshal(data, &m) == nil && m.Name == name && m.Type == "stdio" && slices.Equal(m.Origins, []string{origin}) &&
			strings.EqualFold(filepath.Base(m.Path), "VideoBatch.exe") && (installing || strings.EqualFold(m.Path, filepath.Join(p.bin, "VideoBatch.exe"))) {
			return data, nil
		}
	}
	if installing {
		return nil, fmt.Errorf("已有同名文件，无法确认归属，请检查 %s", path)
	}
	return nil, nil
}

// writeHostFile 先写同目录临时文件再替换。传入 nil 表示回滚到原先没有清单的状态。
func writeHostFile(path string, data []byte) error {
	if data == nil {
		return os.Remove(path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vb-host-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

// removeEmptyDir 仅尝试移除已空的目录。若仍有其他用户或应用的数据就保留。
func removeEmptyDir(path string) error {
	entries, err := os.ReadDir(path)
	if os.IsNotExist(err) || len(entries) > 0 {
		return nil
	}
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// checkInstallDirs 检查成品、临时目录及本地设置目录，安装失败时给出对应位置的提示。
func (p locations) checkInstallDirs() error {
	if _, err := os.Stat(filepath.VolumeName(p.root) + "\\"); err != nil {
		return fmt.Errorf("无法访问 D 盘，请确认 D 盘已连接且可写。%w", err)
	}
	if err := p.checkWork(); err != nil {
		return fmt.Errorf("无法访问扩展数据目录。%w", err)
	}
	if err := p.prepareTemp(); err != nil {
		return fmt.Errorf("请确认 D 盘可写，下载和临时目录可用。%w", err)
	}
	state := filepath.Dir(p.work)
	if err := os.MkdirAll(state, 0700); err != nil {
		return fmt.Errorf("无法创建扩展数据目录。%w", err)
	}
	// 已有目录即使不可写，MkdirAll 也可能成功。用新建的临时文件实际试写，
	// 检查后立即关闭并移除，避免产生假任务或改写用户偏好。
	for _, dir := range []string{p.root, p.temp(), state, p.work} {
		if dir == p.work {
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				continue
			}
		}
		probe, err := os.CreateTemp(dir, ".yq-check-*")
		if err != nil {
			return fmt.Errorf("目录不可写，请检查 %s。%w", dir, err)
		}
		if err = errors.Join(probe.Close(), os.Remove(probe.Name())); err != nil {
			return fmt.Errorf("目录写入检查失败。%w", err)
		}
	}
	return nil
}

// clearSettings 先核验工作目录和偏好文件的归属，再清理未完成任务和保存位置设置。
func (p locations) clearSettings() error {
	if err := p.checkWork(); err != nil {
		return err
	}
	if err := p.checkTemp(); err != nil {
		return err
	}
	state := filepath.Dir(p.work)
	owner := filepath.Join(state, "legacy-profile.json")
	files := []string{p.preference() + ".tmp", p.preference(), owner + ".tmp", owner}
	for _, path := range files {
		if err := stateFile(path); err != nil {
			return fmt.Errorf("设置文件异常，请检查 %s。%w", path, err)
		}
	}
	// 仅枚举本用户目录中符合配置标识格式的直接子项。逐个检查并沿用原有的任务及分片归属校验。
	entries, err := os.ReadDir(state)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	all := []locations{p}
	for _, entry := range entries {
		// 按固定配置标识清理下载记录，不触碰历史中的成品路径或其他文件。
		if id, ok := strings.CutPrefix(entry.Name(), "history-"); ok {
			id, ok = strings.CutSuffix(strings.TrimSuffix(id, ".tmp"), ".json")
			if ok && profilePattern.MatchString(id) {
				path := filepath.Join(state, entry.Name())
				if err := stateFile(path); err != nil {
					return err
				}
				files = append(files, path)
				continue
			}
		}
		if !profileWork(entry.Name()) {
			continue
		}
		q := p
		q.work = filepath.Join(state, entry.Name())
		if err := q.checkWork(); err != nil {
			return err
		}
		all = append(all, q)
	}
	for _, q := range all {
		if err := q.cleanup(); err != nil {
			return err
		}
	}
	for _, path := range files {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, dir := range []string{state, filepath.Dir(state), p.temp()} {
		if err := removeEmptyDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// configureHosts 先收集新旧主机在两个浏览器下要改的值，全部检查通过才开始写入。
func (p locations) configureHosts(keys hostKeys, install bool) (err error) {
	type change struct{ path, before, after string }
	var edits []change
	current := filepath.Join(p.bin, appName+".json")
	previous, err := p.existingManifest(appName, install)
	if err != nil {
		return err
	}
	legacy, err := p.existingManifest(legacyHost, false)
	if err != nil {
		return err
	}
	// ours 表示发现本目录的记录。shared 表示其他路径也持有注册，卸载时需要保留共用数据。
	ours, shared := previous != nil, false
	for _, name := range []string{appName, legacyHost} {
		manifest := filepath.Join(p.bin, name+".json")
		for _, browser := range browserHosts {
			key := browser + name
			before, e := keys.read(key)
			if e != nil {
				return fmt.Errorf("读取本地组件注册项失败。%w", e)
			}
			matches := strings.EqualFold(before, manifest)
			if name == appName {
				ours = ours || matches
				if before != "" && !matches {
					shared = true
					if install {
						// 目录移动后旧清单可能已经不存在，只接受明确指向同名清单的本地绝对路径。
						if !filepath.IsAbs(before) || strings.HasPrefix(before, "\\\\") || !strings.EqualFold(filepath.Base(before), appName+".json") {
							return errors.New("检测到其他主机配置，未更改原注册项。")
						}
						if _, e := os.Stat(before); !os.IsNotExist(e) {
							return errors.New("另一个目录已安装 YQ 扩展组件，请先在原目录卸载。")
						}
					}
				}
				if install {
					if !matches {
						edits = append(edits, change{key, before, manifest})
					}
					continue
				}
			}
			if matches {
				edits = append(edits, change{key, before, ""})
			}
		}
	}

	// 在注册表写入全部成功前保留旧清单。失败时按相反顺序恢复本轮已写入的值，
	// replace 会再次比对现值，避免覆盖同时发生的外部修改。
	next := p.hostManifest(appName)
	rewrite := install && !bytes.Equal(previous, next)
	if rewrite {
		if err = writeHostFile(current, next); err != nil {
			return err
		}
	}
	applied := 0
	defer func() {
		if err == nil {
			return
		}
		for i := applied - 1; i >= 0; i-- {
			edit := edits[i]
			err = errors.Join(err, keys.replace(edit.path, edit.after, edit.before))
		}
		if rewrite {
			err = errors.Join(err, writeHostFile(current, previous))
		}
	}()
	for _, edit := range edits {
		if err = keys.replace(edit.path, edit.before, edit.after); err != nil {
			return fmt.Errorf("更新浏览器注册项失败。%w", err)
		}
		applied++
	}
	// 只有本目录持有注册或有效清单，且无其他目录共用配置时，才允许卸载清理。
	if !install && ours && !shared {
		if err = p.clearSettings(); err != nil {
			return fmt.Errorf("无法完成清理，请检查数据目录和文件占用后重试。%w", err)
		}
	}
	if legacy != nil {
		if err = os.Remove(filepath.Join(p.bin, legacyHost+".json")); err != nil {
			return err
		}
	}
	if !install && previous != nil {
		if err = os.Remove(current); err != nil {
			if legacy != nil {
				err = errors.Join(err, writeHostFile(filepath.Join(p.bin, legacyHost+".json"), legacy))
			}
			return err
		}
	}
	if !install && shared {
		fmt.Println("另一份扩展组件仍在使用，已保留共用设置和未完成任务。")
	}
	return nil
}

// setup 独占安装锁，防止任一配置仍在运行时覆盖清单或清除进度。
func setup(mode string) error {
	if mode != "--install" && mode != "--uninstall" {
		return errors.New("未知安装选项。")
	}
	p, err := dirs()
	if err != nil {
		return err
	}
	unlock, err := lock(p)
	if err != nil {
		return errors.New("本地组件正在使用中。请先在所有浏览器中完成或暂停下载，退出检索结果并关闭扩展弹窗和侧边栏后重试。")
	}
	defer unlock()
	install := mode == "--install"
	extension := filepath.Join(filepath.Dir(p.bin), "extension")
	if install {
		fmt.Println("正在校验扩展和下载组件…")
		if err := verifyExtension(extension); err != nil {
			return err
		}
		if err := verifyTools(p.bin); err != nil {
			return err
		}
		if err := p.checkInstallDirs(); err != nil {
			return err
		}
	}
	if err := p.configureHosts(currentUserKeys{}, install); err != nil {
		return err
	}
	if install {
		fmt.Println("本地组件已就绪。请在 Chrome 或 Edge 的扩展管理页加载或重新加载以下目录。")
		fmt.Println(extension)
		fmt.Println("Chrome 打开 chrome://extensions，Edge 打开 edge://extensions。")
		fmt.Println("开启开发者模式，加载上方的 extension 目录。已从此处加载的扩展请点击「重新加载」。")
		fmt.Println("默认保存位置为 " + p.root + "。请保留完整解压目录。")
	} else {
		fmt.Println("本目录的组件已注销，已下载的视频会保留。请确认已在浏览器中移除扩展。")
	}
	return nil
}

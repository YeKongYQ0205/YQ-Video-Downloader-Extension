using System;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Security.Cryptography;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Media.Imaging;
using System.Windows.Threading;
using YQSetup;

// 这个入口只编入 Tests.exe。所有测试均使用独立的新建目录，注册和启动浏览器均不在测试范围内。
static class Tests
{
    static readonly string here = Directory.GetCurrentDirectory();
    static readonly string root = Path.Combine(here, "安装 ! 示例");
    static readonly string host = Path.Combine(root, @"native\io.yq.video_batch.json");
    static readonly string manifest = Path.Combine(root, @"extension\manifest.json");
    static readonly string[] none = new string[0];
    static int registrations;
    static string copied;
    // 只有主测试进程加载安装向导。复制到 native 的进程替身没有 YQSetup.exe。
    static string current { get { return FileVersionInfo.GetVersionInfo(typeof(Wizard).Assembly.Location).ProductVersion; } }
    static void Require(bool value, string message)
    {
        if (!value) throw new Exception(message);
    }
    static void Reject(Action attempt)
    {
        try { attempt(); }
        catch (IOException) { return; }
        throw new Exception("未拦截异常场景");
    }

    static void Snapshot(Wizard wizard, string name)
    {
        var layout = (FrameworkElement)wizard.View.Content;
        layout.Measure(new Size(674, Double.PositiveInfinity));
        layout.Arrange(new Rect(0, 0, 674, layout.DesiredSize.Height));
        layout.UpdateLayout();
        var image = new RenderTargetBitmap(1011, (int)Math.Ceiling(layout.ActualHeight * 1.5), 144, 144, PixelFormats.Pbgra32);
        image.Render(layout);
        var png = new PngBitmapEncoder();
        png.Frames.Add(BitmapFrame.Create(image));
        using (var output = new FileStream(name + ".png", FileMode.CreateNew)) png.Save(output);
    }

    static void RegisterFake(string target)
    {
        Require(target == root, "目标不符");
        registrations++;
        if (File.Exists(host)) return;
        // 模拟原生组件首次注册成功后的文件，不写入系统。
        var exe = Path.Combine(target, @"native\VideoBatch.exe").Replace(@"\", @"\\");
        File.WriteAllText(host, "{\"name\":\"io.yq.video_batch\",\"path\":\"" + exe +
            "\",\"type\":\"stdio\",\"allowed_origins\":[\"chrome-extension://lbejlpnolbjlimbdplmfjokcigkgepkd/\"]}");
    }

    static void VerifyFiles(string root)
    {
        var entries = File.ReadAllLines(Path.Combine(root, "SHA256SUMS.txt"));
        Require(entries.Length == 35, "清单文件数不符");
        foreach (var line in entries)
        {
            using (var input = File.OpenRead(Path.Combine(root, line.Substring(66))))
            using (var sha = SHA256.Create())
                Require(BitConverter.ToString(sha.ComputeHash(input)).Replace("-", "").ToLowerInvariant() ==
                    line.Substring(0, 64), "安装内容与发行文件不符");
        }
        Require(!Directory.GetDirectories(root, ".yq-*").Any(), "存在未清理的临时文件");
    }

    // 通过控件的真实点击事件验证切换逻辑；不读写 Windows 剪贴板。
    static T Control<T>(Wizard wizard, string name) where T : class
    {
        T result = wizard.View.FindName(name) as T;
        Require(result != null, "缺少控件 " + name);
        return result;
    }
    static string Label(Wizard w, string name) { return Control<TextBlock>(w, name).Text; }
    static string Caption(Wizard w, string name) { return Control<Button>(w, name).Content.ToString(); }
    static bool Visible(Wizard w, string name) { return Control<UIElement>(w, name).Visibility == Visibility.Visible; }
    static void Click(Wizard w, string name)
    {
        var b = Control<Button>(w, name);
        Require(b.IsEnabled && Visible(w, name), "按钮不可用 " + name);
        b.RaiseEvent(new RoutedEventArgs(Button.ClickEvent, b));
    }

    static void CheckLockedLocation(Wizard wizard, string expected, string other)
    {
        Require(!Visible(wizard, "BrowseLocation") && !Visible(wizard, "ResetLocation"),
            "更新或修复不得允许切换目录");
        Click(wizard, "LocationToggle");
        var location = Control<TextBox>(wizard, "Location");
        Require(Visible(wizard, "LocationBox") && location.IsReadOnly && location.Text == expected,
            "更新或修复应只读显示原安装位置");
        // 即使通过代码修改只读文本框，也不能将已识别的安装重定向到另一目录。
        location.Text = other;
        Click(wizard, "LocationToggle");
    }

    static async Task CheckLocationChoices(string fallback)
    {
        string selected = Directory.CreateDirectory(Path.Combine(here, "自选位置 (一)")).FullName;
        string choice = null, initial = null;
        bool failedPicker = false;
        var w = new Wizard(() => Install.Discover(fallback, none), RegisterFake, delegate {}, plan => {
            if (plan.Root == fallback) throw new IOException("安装盘空间不足");
            Install.Preflight(plan);
        }, (owner, start) => {
            initial = start;
            if (failedPicker) throw new IOException("选择窗口不可用");
            return choice;
        });
        var box = Control<TextBox>(w, "Location");
        Require(Visible(w, "Welcome") && Visible(w, "LocationError") && !Visible(w, "StorageChecks"),
            "默认盘空间不足时必须允许更换目录");
        Click(w, "BrowseLocation");
        Require(initial == here && box.Text == fallback && Visible(w, "LocationError"),
            "取消选择应保留原值和提示，未创建的目录应从已有上级打开");
        failedPicker = true;
        Click(w, "BrowseLocation");
        Require(Visible(w, "Welcome") && !box.IsReadOnly && box.Text == fallback, "浏览失败后应可手动输入");
        failedPicker = false;
        choice = selected;
        Click(w, "BrowseLocation");
        Require(box.Text == selected && Visible(w, "StorageChecks") && !Visible(w, "LocationError") &&
            !Directory.EnumerateFileSystemEntries(selected).Any(), "选择有效目录后应重新预检且不提前写入");
        Snapshot(w, "browse");
        choice = null;
        Click(w, "BrowseLocation");
        Require(initial == selected && box.Text == selected && Visible(w, "StorageChecks"), "重新浏览取消后丢失自选位置");
        Click(w, "ResetLocation");
        Require(box.Text == fallback && Visible(w, "LocationError") && !Visible(w, "StorageChecks"),
            "恢复默认没有重新检查安装盘");
        Console.WriteLine("PASS 默认盘不足、浏览已有目录、取消、浏览失败与恢复默认");

        string occupied = Path.Combine(selected, "保留.txt");
        File.WriteAllText(occupied, "保留");
        foreach (string path in new[] { "", "相对目录", @"\\server\share\YQ", Path.GetPathRoot(here),
                here + @"\..\别处", here + @"\CON.txt", here + @"\错误?名称", here + @"\子目录:流",
                here + @"\末尾.", here + @"\末尾 \子目录", here + @"\" + new string('x', 280),
                occupied, Path.Combine(occupied, "新目录"), selected })
        {
            box.Text = path;
            await w.Advance();
            Require(Visible(w, "Welcome") && Visible(w, "LocationError") && !Visible(w, "StorageChecks") &&
                registrations == 0 && !Directory.Exists(fallback), "未阻止无效或被占用的位置 " + path);
        }
        var busy = new Wizard(() => Install.Discover(selected, none), RegisterFake);
        Require(Visible(busy, "Welcome") && Visible(busy, "LocationError") && !Control<TextBox>(busy,"Location").IsReadOnly &&
            File.ReadAllText(occupied) == "保留", "默认目录被其他文件占用时应保留文件并允许改选");
        Console.WriteLine("PASS 无效路径、盘符根目录、网络路径、设备名、超长路径、同名文件及非空目录");

        // 注册所在的分区暂时离线，不能默认为首次安装，避免往其他盘写入第二份。
        string offline = "ZYXWVUTSRQPONMLKJIHGFEDC".Select(c => c + @":\")
            .Except(Environment.GetLogicalDrives(), StringComparer.OrdinalIgnoreCase).FirstOrDefault();
        if (offline != null)
        {
            string record = Path.Combine(offline, @"YQ\native\io.yq.video_batch.json");
            var disconnected = new Wizard(() => Install.Discover(fallback, new[] { record }), RegisterFake);
            Require(!Visible(disconnected, "Welcome") && Caption(disconnected, "Primary") == "重新检查",
                "原安装盘离线时不应切换到首次安装");
            Console.WriteLine("PASS 原安装盘离线时等待重新检查，不改为首次安装");
        }
    }

    static void CheckGuide(Wizard w)
    {
        Require(Label(w, "Ready") == "电脑端已安装" && Label(w, "GuideTitle").Contains("Chrome") &&
            Visible(w, "AddPanel") && !Visible(w, "ReloadPanel") && !Visible(w, "Welcome"), "首次引导错误");
        Require(!Visible(w, "AddressBox"), "备用地址默认应折叠");
        Click(w, "FindPage");
        Click(w, "CopyAddress");
        Require(copied == "chrome://extensions", "Chrome 地址错误");
        Click(w, "CopyPath");
        Require(copied == Path.Combine(root, "extension") && !Visible(w, "AddressBox"), "复制内容错误");
        Click(w, "Edge");
        Require(Label(w, "Manager").Contains("开发人员模式") && Label(w, "LoadGuide").Contains("加载解压缩"), "Edge 引导错误");
        Click(w, "FindPage");
        Click(w, "CopyAddress");
        Require(copied == "edge://extensions" && Caption(w, "CopyPath") == "复制扩展路径", "Edge 地址或复制状态错误");
        Snapshot(w, "edge-address");
        Click(w, "SwitchGuide");
        Require(Visible(w, "EdgeReload") && Visible(w, "ReloadPanel") && !Visible(w,"AddPanel"), "应切换为 Edge 重新加载");
        Snapshot(w, "edge-reload");
        Click(w, "HelpButton");
        Require(Visible(w, "Help") && Label(w,"Lead").Contains("重新连接"), "缺少连接帮助");
        Snapshot(w, "help");
        Click(w, "Primary");
        Require(Visible(w, "Browser") && Visible(w, "EdgeReload"), "帮助返回丢失原步骤");
        Click(w, "Chrome");
        Require(Visible(w, "ChromeReload") && !Visible(w, "EdgeReload"), "Chrome 示意错误");
        Click(w, "SwitchGuide");
        Require(Visible(w, "AddPanel") && Label(w, "LoadGuide").Contains("加载已解压"), "应返回添加说明");
        Console.WriteLine("PASS 单页引导、两个浏览器、复制路径和地址、帮助返回、添加与重新加载切换");
    }

    // 可选传入上个版本的完整发行目录。只复制已列入发行清单的文件，在副本内模拟失败再更新。
    static async Task CheckPreviousRelease(string directory)
    {
        string target = Path.Combine(here, "原目录升级");
        var list = File.ReadAllLines(Path.Combine(root, "SHA256SUMS.txt"));
        foreach (string name in list.Select(line => line.Substring(66)).Concat(new[] {"SHA256SUMS.txt"}))
        {
            string file = Path.Combine(target, name);
            Directory.CreateDirectory(Path.GetDirectoryName(file));
            File.Copy(Path.Combine(directory, name), file);
        }
        string config = Path.Combine(target, @"native\io.yq.video_batch.json");
        File.WriteAllText(config, File.ReadAllText(host).Replace(Path.GetFileName(root), Path.GetFileName(target)));
        string before = File.ReadAllText(config);
        string extra = Path.Combine(target, "保留文件.txt");
        File.WriteAllText(extra, "不能改动");
        var from = Install.Discover(root, new[] { config });
        Require(from.Existing && (from.TestBuild || from.Previous < new Version(current)) && from.Root == target, "需要有效旧版目录");
        var update = new Wizard(() => Install.Discover(root, new[] {config}), dir => {
            Require(dir == target, "原目录错误");
            Require(FileVersionInfo.GetVersionInfo(Path.Combine(dir, @"native\VideoBatch.exe")).ProductVersion == current, "宿主版本错误");
        });
        Require(Caption(update, "Primary") == "更新到 v" + current, "升级操作文案错误");
        Snapshot(update, "actual-update");
        bool attempted = false;
        Reject(() => Install.Run(from, delegate {}, CancellationToken.None, dir => {
            attempted = true;
            throw new IOException("模拟注册失败");
        }));
        Require(attempted, "旧版升级在注册前意外失败");
        VerifyFiles(target);
        Require(Install.Discover(root, new[] {config}).Previous == from.Previous, "旧版未恢复");
        await update.Advance();
        Require(Label(update,"Ready") == "电脑端已更新" && Visible(update, "ReloadPanel"), "更新后应提示重新加载");
        Snapshot(update, "actual-updated");
        VerifyFiles(target);
        Require(File.ReadAllText(Path.Combine(target,"SHA256SUMS.txt")) == File.ReadAllText(Path.Combine(root,"SHA256SUMS.txt")) &&
            File.ReadAllText(extra) == "不能改动" && before == File.ReadAllText(config), "升级后清单、用户文件或原注册文件不符");
        Console.WriteLine("PASS 完整发行目录 v" + from.Previous + " → v" + current + "、注册失败回滚及全部文件摘要");
    }

    static async Task Check(string[] args)
    {
        string fallback = Path.Combine(here, "默认安装目录");
        await CheckLocationChoices(fallback);
        var fresh = new Wizard(() => Install.Discover(fallback, none), RegisterFake, value => copied = value, Install.Preflight);
        var location = Control<TextBox>(fresh, "Location");
        Require(Visible(fresh, "LocationBox") && !location.IsReadOnly && location.Text == fallback,
            "首装首页必须能查看并修改默认安装目录");
        Require(fresh.View.FindName("SwitchGuide") is Button, "缺少添加与重新加载两种引导的切换入口");
        Require(Visible(fresh, "BrowseLocation") && !Visible(fresh, "LocationToggle") &&
            Caption(fresh,"Primary") == "开始安装", "首装缺少浏览按钮");
        Snapshot(fresh, "welcome");
        location.Text = root;
        Require(!Visible(fresh, "StorageChecks"), "换盘后不应沿用原路径的空间检查");
        Click(fresh, "ResetLocation");
        Require(location.Text == fallback && Visible(fresh, "StorageChecks") && !Directory.Exists(fallback),
            "恢复默认值未重新检查或提前创建了安装目录");
        location.Text = here;
        await fresh.Advance();
        Require(Visible(fresh, "Welcome") && Visible(fresh, "LocationError") &&
            !Visible(fresh, "StorageChecks") && registrations == 0, "非空目录应允许就地改选");
        Snapshot(fresh, "location-error");
        location.Text = "\"" + root.Replace('\\', '/') + "/\"";
        Require(!Directory.Exists(root) && !Visible(fresh, "LocationError"), "修改路径后保留了过期错误");
        fresh.View.ShowActivated = false;
        fresh.View.ShowInTaskbar = false;
        fresh.View.Opacity = 0;
        fresh.View.Show();
        fresh.View.UpdateLayout();
        Snapshot(fresh, "custom");
        var job = fresh.Advance();
        await Task.Delay(220);
        Snapshot(fresh, "progress");
        await job;
        fresh.View.UpdateLayout();
        Require(fresh.View.ActualHeight <= SystemParameters.WorkArea.Height + 2, "窗口超出工作区");
        fresh.View.Hide();
        Snapshot(fresh, "browser");
        Require(registrations == 1 && ((UIElement)fresh.View.FindName("Browser")).Visibility == Visibility.Visible,
            "首次安装未完成 " + ((TextBlock)fresh.View.FindName("Lead")).Text);
        Require(!Directory.Exists(fallback), "自选路径后仍写入了默认目录");
        VerifyFiles(root);
        Require(((TextBox)fresh.View.FindName("FolderPath")).Text == Path.Combine(root, "extension"), "扩展路径不符");
        Console.WriteLine("PASS 首次安装、36 个文件、中文和特殊字符目录、完成页路径");

        CheckGuide(fresh);
        var old = Install.Discover(Path.Combine(here, "unused"), new[] { host, host });
        Require(old.Root == root && old.Existing, "未找到原安装");
        bool registered = false;
        var late = new Wizard(() => Install.Discover(fallback, registered ? new[] { host } : none), RegisterFake);
        Control<TextBox>(late, "Location").Text = Path.Combine(here, "不应出现");
        registered = true;
        await late.Advance();
        Require(Visible(late, "Welcome") && Visible(late, "GuideOnly") && registrations == 1 &&
                !Directory.Exists(Path.Combine(here, "不应出现")), "选址期间发现原安装，应先切换至原目录修复");
        CheckLockedLocation(late, root, fallback);
        Console.WriteLine("PASS 安装前重新检测到注册信息后锁定原目录，不写入用户刚选的位置");
        var note = Path.Combine(root, "保留.txt");
        File.WriteAllText(note, "保留");
        string local = File.ReadAllText(host);
        var only = new Wizard(() => old, RegisterFake, value => {throw new IOException("复制失败");}, Install.Preflight);
        Click(only, "GuideOnly");
        Require(Visible(only,"AddPanel") && Label(only,"Ready") == "浏览器设置" && registrations == 1, "仅查看引导不应注册或提示已修复");
        Click(only, "CopyPath");
        Require(Visible(only,"Feedback") && Label(only,"Feedback").Contains("Ctrl+C"), "复制失败应提供手动复制");
        var noSpace = new Wizard(() => old, RegisterFake, delegate {}, p => { throw new IOException("安装盘空间不足"); });
        Require(Visible(noSpace, "GuideOnly") && !Visible(noSpace, "Welcome"), "同版空间不足时应可只看引导");
        Click(noSpace, "GuideOnly");
        Require(Visible(noSpace, "AddPanel") && !Visible(noSpace, "ReadyIcon") && registrations == 1, "只看引导时不能注册或宣称成功");
        var repair = new Wizard(() => old, RegisterFake);
        CheckLockedLocation(repair, root, fallback);
        Snapshot(repair, "repair");
        Require(Caption(repair,"Primary") == "检查并修复", "同版本按钮错误");
        Require(!Label(repair,"Notice").Contains("可能无法保留"), "正式版修复误报早期升级警告");
        await repair.Advance();
        Require(Label(repair,"Ready") == "电脑端已修复" && Visible(repair,"ReloadPanel"), "同版修复后步骤错误");
        Require(registrations == 2, "同版本修复失败");
        Snapshot(repair, "reload");
        Console.WriteLine("PASS 识别原注册目录、同版本重复安装");

        string original = File.ReadAllText(manifest);
        string missing = Path.Combine(here, "未注册的原目录");
        Directory.CreateDirectory(Path.Combine(missing, "extension"));
        File.WriteAllText(Path.Combine(missing, @"extension\manifest.json"), original);
        var discovered = Install.Discover(root, new[] { Path.Combine(missing, @"native\io.yq.video_batch.json") });
        Require(discovered.Root == missing && discovered.Existing, "本机清单丢失时未找到原安装");
        Console.WriteLine("PASS 丢失本地清单时沿用已注册的扩展目录");
        // 正式版与内测版存在同号的可能；只凭数字放行会覆盖未来发行版。
        string testManifest = String.Join("\n", File.ReadAllLines(manifest).Where(line => !line.Contains("\"version_name\"")));
        foreach (string future in new[] { "1.0.2", "1.7.5", "1.7.6", "2.0.0" })
        {
            if (new Version(future) <= new Version(current)) continue;
            File.WriteAllText(manifest, original.Replace(current, future));
            Reject(() => Install.Discover(root, none));
        }
        File.WriteAllText(manifest, testManifest.Replace(current,"9.0.0"));
        Reject(() => Install.Discover(root, none));
        File.WriteAllText(manifest, testManifest.Replace(current,"1.7.6"));
        var testUpdate = new Wizard(() => Install.Discover(root,none), RegisterFake);
        Require(Caption(testUpdate,"Primary") == "更新到 v" + current && Label(testUpdate,"Lead").Contains("正式版"),
            "未识别测试版安装");
        Console.WriteLine("PASS 识别测试版，保护更高的正式版，同版修复不显示迁移警告");
        File.WriteAllText(manifest, original.Replace("YQ视频下载器", "其他扩展"));
        Reject(() => Install.Discover(root, none));
        Reject(() => Install.Discover(root, new[] { @"\\server\share\native\io.yq.video_batch.json" }));
        var conflict = Path.Combine(here, "other");
        Directory.CreateDirectory(Path.Combine(conflict, "native"));
        string another = Path.Combine(conflict, @"native\io.yq.video_batch.json");
        File.WriteAllText(another, local.Replace(Path.GetFileName(root), "other"));
        Reject(() => Install.Discover(root, new[] { host, another }));
        Console.WriteLine("PASS 拒绝降级、其他扩展、网络路径、两份注册冲突");

        var blocked = new Wizard(() => {throw new InstallBlocked("已安装更高版本");}, RegisterFake);
        Require(Caption(blocked,"Primary") == "关闭", "降级应停止");
        int checks = 0;
        File.WriteAllText(manifest,testManifest.Replace(current,"1.4.2"));
        var legacy = new Wizard(() => Install.Discover(root,none), RegisterFake, delegate {}, plan => {
            if (++checks == 1) throw new IOException("没有找到 D 盘");
        });
        Require(Caption(legacy,"Primary") == "重新检查" && !Visible(legacy,"Welcome"), "预检失败不得显示绿色状态");
        Snapshot(legacy,"disk");
        await legacy.Advance();
        Require(checks == 2 && Label(legacy,"Notice").Contains("可能无法保留"), "重试或旧版升级警告缺失");
        Snapshot(legacy,"legacy");
        Console.WriteLine("PASS 同版只查看、复制异常、缺盘重试、早期升级警告");
        string prior = testManifest.Replace(current, "1.7.5");
        File.WriteAllText(manifest, prior);
        string changed = Path.Combine(root, @"extension\popup.js");
        File.WriteAllText(changed, "模拟旧文件");
        var upgrade = Install.Discover(root, new[] { host });
        Task unlock = null;
        var failure = new Wizard(() => upgrade, path => {
            // 模拟替换成功后文件被短暂读取，注册失败时回滚须能等到读取者释放句柄。
            var reader = File.OpenRead(changed);
            unlock = Task.Delay(200).ContinueWith(task => reader.Dispose(), TaskScheduler.Default);
            throw new IOException("本地组件正在使用中，请先暂停下载，关闭 YQ 弹窗和侧边栏后重试。");
        });
        Require(Caption(failure,"Primary") == "更新到 v" + current, "旧版应显示更新按钮");
        CheckLockedLocation(failure, root, fallback);
        Snapshot(failure,"update");
        await failure.Advance();
        Require(unlock != null, "未执行注册阶段的故障模拟");
        await unlock;
        Snapshot(failure, "failure");
        Require(!Directory.Exists(fallback), "升级改动了默认目录");
        Require(File.ReadAllText(manifest) == prior, "升级失败未还原版本清单");
        Require(File.ReadAllText(changed) == "模拟旧文件" && !Directory.EnumerateDirectories(root, ".yq-*").Any(),
            "升级失败时未能还原短暂被占用的文件：" + Label(failure, "Lead"));
        Install.Run(upgrade, delegate {}, CancellationToken.None, RegisterFake);
        VerifyFiles(root);
        Require(File.ReadAllText(note) == "保留" && File.ReadAllText(host) == local, "改写用户文件或配置");
        Console.WriteLine("PASS 升级失败回滚、原地升级、保留其他文件与本机清单");

        File.WriteAllText(changed, "模拟自定义内容");
        using (File.OpenRead(changed))
            Reject(() => Install.Run(old, delegate {}, CancellationToken.None, RegisterFake));
        Require(File.ReadAllText(changed) == "模拟自定义内容", "占用时不应覆盖文件");
        Install.Run(old, delegate {}, CancellationToken.None, RegisterFake);
        VerifyFiles(root);
        Console.WriteLine("PASS 程序文件被占用时停止安装，解除占用后可修复");

        // 使用另一份不完整的安装，验证持续占用时能保留原件并明确提示恢复路径。
        string locked = Path.Combine(missing, @"extension\popup.js");
        File.WriteAllText(locked, "待恢复的旧文件");
        FileStream held = null;
        try
        {
            Install.Run(discovered, delegate {}, CancellationToken.None, path => {
                held = File.OpenRead(locked);
                throw new IOException("模拟注册失败");
            });
            throw new Exception("未报告回滚受阻");
        }
        catch (InstallBlocked e)
        {
            string backup = Directory.GetDirectories(missing, ".yq-*").Single();
            Require(held != null && e.Message.Contains(backup) &&
                File.ReadAllText(Path.Combine(backup, @"previous\extension\popup.js")) == "待恢复的旧文件",
                "持续占用时没有保留或提示备份");
        }
        finally { if (held != null) held.Dispose(); }
        Console.WriteLine("PASS 回滚遇到持续文件锁时保留备份并显示恢复位置");

        var empty = Path.Combine(here, "重试");
        var clean = Install.Discover(empty, none);
        using (var cancel = new CancellationTokenSource())
        {
            try
            {
                Install.Run(clean, (percent, message) => { if (percent >= 6) cancel.Cancel(); }, cancel.Token, RegisterFake);
                throw new Exception("未能取消");
            }
            catch (OperationCanceledException) {}
        }
        Require(!Directory.EnumerateFileSystemEntries(empty).Any(), "取消后有残留");
        string attempted = null;
        var retry = new Wizard(() => Install.Discover(fallback, none), path => {
            attempted = path;
            throw new IOException("模拟失败");
        }, delegate {}, Install.Preflight, (owner, start) => empty);
        Click(retry, "BrowseLocation");
        await retry.Advance();
        Require(attempted == empty && !Visible(retry, "Welcome") && Caption(retry, "Primary") == "重新检查",
            "未在浏览选中的文件夹尝试注册");
        await retry.Advance();
        Require(Visible(retry, "Welcome") && Control<TextBox>(retry, "Location").Text == empty &&
            !Directory.Exists(fallback), "注册失败后重试丢失自选位置");
        Require(!Directory.EnumerateFileSystemEntries(empty).Any() && !Install.Discover(empty, none).Existing, "新装失败无法重试");
        Console.WriteLine("PASS 安装中取消、首次注册失败后可重试");

        if (args.Length == 1) await CheckPreviousRelease(args[0]);

        // 用只会输出固定信息的测试副本验证真实的进程启动、UTF-8 重定向和失败返回值。
        foreach (string name in new[] { "ok", "fail" })
        {
            string dir = Path.Combine(here, name);
            string native = Directory.CreateDirectory(Path.Combine(dir, "native")).FullName;
            File.Copy(Path.Combine(here, "Tests.exe"), Path.Combine(native, "VideoBatch.exe"));
            if (name == "ok") Install.Register(dir);
            else Reject(() => Install.Register(dir));
        }
        Console.WriteLine("PASS 隐藏调用 --install、中文输出和非零退出码");
    }

    [STAThread]
    static int Main(string[] args)
    {
        if (args.Length == 1 && args[0] == "--install")
        {
            Console.OutputEncoding = new UTF8Encoding(false);
            if (new DirectoryInfo(here).Parent.Name == "ok") { Console.WriteLine("本地组件已就绪。"); return 0; }
            Console.Error.WriteLine("测试注册失败。");
            return 1;
        }
        try
        {
            var app = new Application();
            SynchronizationContext.SetSynchronizationContext(new DispatcherSynchronizationContext());
            var frame = new DispatcherFrame();
            var job = Check(args);
            job.ContinueWith(t => { frame.Continue = false; }, TaskScheduler.FromCurrentSynchronizationContext());
            Dispatcher.PushFrame(frame);
            job.GetAwaiter().GetResult();
            GC.KeepAlive(app);
            return 0;
        }
        catch (Exception e) { Console.Error.WriteLine(e); return 1; }
    }
}

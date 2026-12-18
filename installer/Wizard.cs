using System;
using System.Diagnostics;
using System.IO;
using System.Threading;
using System.Threading.Tasks;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Markup;
using System.Windows.Media;
using System.Windows.Media.Imaging;

namespace YQSetup
{
    public sealed class Wizard
    {
        public readonly Window View;
        readonly Func<Plan> detect;
        readonly Action<string> register;
        Plan plan;
        CancellationTokenSource cancel;
        readonly Action<string> clipboard;
        readonly Action<Plan> preflight;
        readonly Func<Window, string, string> pickFolder;
        string defaultLocation;
        enum Screen { Home, Working, Guide, Help, Retry, Blocked }
        Screen screen;
        string operation = "安装";
        bool done, committing, edge, adding;

        [STAThread]
        static int Main()
        {
            bool first;
            using (var only = new Mutex(false, @"Local\YQ.VideoBatch.Setup", out first))
            {
                if (!first)
                {
                    MessageBox.Show("安装向导已打开。请返回原窗口继续。", "YQ视频下载器");
                    return 1;
                }
                try
                {
                    var app = new Application();
                    var wizard = new Wizard(Install.Detect, Install.Register);
                    app.Run(wizard.View);
                    return wizard.done ? 0 : 1;
                }
                catch (Exception e)
                {
                    MessageBox.Show("安装向导无法启动。请检查安装包是否完整。\n" + e.Message,
                        "YQ视频下载器", MessageBoxButton.OK, MessageBoxImage.Error);
                    return 1;
                }
            }
        }

        T Part<T>(string name) where T : class { return (T)View.FindName(name); }
        Button Btn(string name) { return Part<Button>(name); }
        void Text(string name, string value) { Part<TextBlock>(name).Text = value; }
        void Show(string name, bool visible)
        {
            Part<UIElement>(name).Visibility = visible ? Visibility.Visible : Visibility.Collapsed;
        }

        public Wizard(Func<Plan> locate, Action<string> configure)
            : this(locate, configure, Clipboard.SetText, Install.Preflight) { }

        // 测试时注入独立的注册、复制和预检回调，正式入口始终使用当前用户的真实环境。
        public Wizard(Func<Plan> locate, Action<string> configure, Action<string> copy, Action<Plan> inspect)
            : this(locate, configure, copy, inspect, FolderPicker.Choose) { }

        public Wizard(Func<Plan> locate, Action<string> configure, Action<string> copy, Action<Plan> inspect,
                      Func<Window, string, string> browse)
        {
            detect = locate;
            register = configure;
            clipboard = copy;
            preflight = inspect;
            pickFolder = browse;
            var assembly = typeof(Wizard).Assembly;
            using (var xaml = assembly.GetManifestResourceStream("Wizard.xaml"))
                View = (Window)XamlReader.Load(xaml);
            using (var icon = assembly.GetManifestResourceStream("logo.png"))
            {
                var logo = BitmapFrame.Create(icon, BitmapCreateOptions.PreservePixelFormat, BitmapCacheOption.OnLoad);
                View.Icon = logo;
                Part<Image>("Logo").Source = logo;
                Part<Image>("CardLogo").Source = logo;
            }
            View.Title = "YQ视频下载器   v" + Metadata.Version + "   ·   安装向导";
            View.MaxHeight = SystemParameters.WorkArea.Height;
            View.MaxWidth = SystemParameters.WorkArea.Width;
            // 切换步骤时保持窗口中心稳定。可用高度较小时由正文滚动，底栏按钮始终可见。
            View.SizeChanged += (sender, e) => {
                if (!View.IsLoaded || !e.HeightChanged || e.PreviousSize.Height <= 0 || View.WindowState != WindowState.Normal) return;
                Rect area = SystemParameters.WorkArea;
                if (area.Contains(new Point(View.Left + View.Width / 2, View.Top + e.PreviousSize.Height / 2)))
                    View.Top = Math.Max(area.Top, Math.Min(area.Bottom - e.NewSize.Height,
                        View.Top + (e.PreviousSize.Height - e.NewSize.Height) / 2));
            };

            Btn("Primary").Click += async delegate { await Advance(); };
            Btn("CloseButton").Click += delegate { View.Close(); };
            Btn("LocationToggle").Click += delegate { ToggleLocation(!Shown("LocationBox")); };
            Btn("BrowseLocation").Click += delegate { BrowseLocation(); };
            Btn("ResetLocation").Click += delegate {
                if (!CanChoose) return;
                Part<TextBox>("Location").Text = defaultLocation;
                CheckLocation();
            };
            Part<TextBox>("Location").TextChanged += delegate {
                if (!CanChoose) return;
                // 编辑过程中不反复访问磁盘，也不沿用上个目录的检查结果。
                LocationFeedback(false, "");
            };
            Btn("GuideOnly").Click += delegate { Guide(true); };
            Btn("Chrome").Click += delegate { edge = false; Guide(adding); };
            Btn("Edge").Click += delegate { edge = true; Guide(adding); };
            Btn("SwitchGuide").Click += delegate { Guide(screen == Screen.Help || !adding); };
            Btn("FindPage").Click += delegate { ToggleAddress(!Shown("AddressBox")); };
            Btn("CopyAddress").Click += delegate { Copy(false); };
            Btn("CopyPath").Click += delegate { Copy(true); };
            Btn("HelpButton").Click += delegate {
                Page(Screen.Help, "YQ 显示「未连接」？", "先在 YQ 里点「重新连接」。", "", "返回操作步骤");
                Btn("SwitchGuide").Content = "找不到 YQ？查看添加步骤";
            };
            Btn("OpenFolder").Click += delegate {
                try { Process.Start(new ProcessStartInfo(plan.Root) { UseShellExecute = true, Verb = "open" }); }
                catch { Feedback("请在资源管理器中打开 " + plan.Root); }
            };
            View.Closing += (sender, e) => {
                if (cancel == null) return;
                e.Cancel = true;
                if (!committing)
                {
                    cancel.Cancel();
                    Btn("CloseButton").IsEnabled = false;
                    Text("Footer", "正在取消" + operation + "…");
                }
            };
            View.PreviewKeyDown += (sender, e) => {
                if (e.Key != Key.Escape) return;
                e.Handled = true;
                if (screen == Screen.Help) Guide(adding);
                else View.Close();
            };
            Prepare();
        }

        bool Shown(string name) { return Part<UIElement>(name).Visibility == Visibility.Visible; }

        bool CanChoose { get { return screen == Screen.Home && plan != null && !plan.Existing; } }

        void LocationFeedback(bool valid, string error)
        {
            var box = Part<TextBox>("Location");
            Btn("ResetLocation").IsEnabled = !String.Equals(box.Text, defaultLocation, StringComparison.OrdinalIgnoreCase);
            Show("StorageChecks", valid);
            Text("LocationError", error);
            Show("LocationError", error.Length != 0);
            Show("LocationHint", error.Length == 0);
            System.Windows.Automation.AutomationProperties.SetHelpText(box,
                error.Length != 0 ? error : Part<TextBlock>("LocationHint").Text);
        }

        void BrowseLocation()
        {
            if (!CanChoose) return;
            var box = Part<TextBox>("Location");
            try
            {
                string selection = pickFolder(View, Install.PickerStart(box.Text));
                if (String.IsNullOrEmpty(selection)) return;
                box.Text = selection;
                CheckLocation();
            }
            catch (Exception)
            {
                LocationFeedback(false, "无法打开文件夹选择框。请直接输入安装路径。");
                box.Focus();
            }
        }

        // 失败时留在首装页。只有通过检查的完整路径才会进入安装计划和后续浏览器引导。
        bool CheckLocation()
        {
            var box = Part<TextBox>("Location");
            try
            {
                var selected = Install.SelectLocation(plan, box.Text);
                preflight(selected);
                plan = selected;
                box.Text = plan.Root;
                LocationFeedback(true, "");
                return true;
            }
            catch (Exception e)
            {
                string message = e.Message;
                if (e is UnauthorizedAccessException) message = "安装目录不可写，请选择有写入权限的文件夹。";
                else if (e is PathTooLongException) message = "安装路径过长，请选择层级更少的文件夹。";
                else if (e is ArgumentException || e is NotSupportedException) message = "路径格式有误，请改选本机文件夹。";
                LocationFeedback(false, message);
                return false;
            }
        }

        void ToggleLocation(bool expand)
        {
            Show("LocationBox", expand);
            Btn("LocationToggle").Content = expand ? "收起安装位置" : "查看安装位置";
        }

        void ToggleAddress(bool expand)
        {
            Show("AddressBox", expand);
            Btn("FindPage").Content = expand ? "收起地址" : "找不到入口？";
        }

        void Feedback(string message)
        {
            Text("Feedback", message);
            Show("Feedback", message.Length > 0);
        }

        void ResetCopy()
        {
            Btn("CopyPath").Content = "复制扩展路径";
            Btn("CopyAddress").Content = "复制地址";
            Btn("CopyPath").Style = (Style)View.FindResource("Main");
            Btn("Primary").Style = (Style)View.FindResource(adding ? (object)typeof(Button) : "Main");
            Feedback("");
        }

        // 只在明确点击时更改剪贴板。两个复制操作互斥，避免把浏览器网址粘贴到文件夹选择框。
        void Copy(bool path)
        {
            ResetCopy();
            string value = path ? plan.Extension : Part<TextBox>("Address").Text;
            try
            {
                clipboard(value);
                if (path)
                {
                    ToggleAddress(false);
                    Btn("CopyPath").Content = "已复制路径";
                    Btn("CopyPath").Style = (Style)View.FindResource(typeof(Button));
                    Btn("Primary").Style = (Style)View.FindResource("Main");
                }
                else
                {
                    Btn("CopyAddress").Content = "已复制地址";
                    if (adding) Feedback("打开扩展管理页后，请复制第 2 步的扩展路径。");
                }
            }
            catch
            {
                var box = Part<TextBox>(path ? "FolderPath" : "Address");
                box.Focus();
                box.SelectAll();
                Feedback("自动复制失败。请按 Ctrl+C 复制选中的内容。");
            }
        }

        // 集中切换可见区域。引导页不显示首页的路径、检查结果和安装按钮。
        void Page(Screen next, string title, string lead, string footer, string primary)
        {
            screen = next;
            bool home = next == Screen.Home, guide = next == Screen.Guide, working = next == Screen.Working;
            Show("Welcome", home);
            Show("Working", working);
            Show("Hero", !guide);
            Show("Browser", guide);
            Show("Help", next == Screen.Help);
            Show("OpenFolder", guide);
            Show("GuideOnly", home && operation == "修复");
            Show("SwitchGuide", guide || next == Screen.Help);
            Show("CloseButton", home || working || next == Screen.Retry);
            Text("Heading", title);
            Text("Lead", lead);
            Text("Footer", footer);
            Btn("Primary").Content = primary;
            Btn("Primary").Style = (Style)View.FindResource("Main");
            Btn("Primary").IsDefault = home;
            Btn("Primary").IsEnabled = !working;
            Btn("CloseButton").IsEnabled = true;
            Part<ScrollViewer>("Page").ScrollToTop();
        }

        void Prepare(Plan detected = null)
        {
            var location = Part<TextBox>("Location");
            string retryLocation = plan != null && !plan.Existing ? location.Text : null;
            plan = null;
            operation = "安装";
            try
            {
                plan = detected ?? detect();
                bool repair = !plan.TestBuild && plan.Previous == new Version(Metadata.Version);
                bool legacy = plan.TestBuild && plan.Previous <= new Version(1, 4, 2);
                operation = !plan.Existing ? "安装" : repair ? "修复" : "更新";
                if (!plan.Existing)
                {
                    Page(Screen.Home, "安装 YQ视频下载器", "支持 Chrome 和 Edge，无需手动解压。", "仅为当前用户安装", "开始安装");
                    Text("Advice", "安装后，请在浏览器里添加 YQ。");
                    Text("Notice", "只需添加一次，向导会带你完成。");
                }
                else
                {
                    preflight(plan);
                    if (repair)
                        Page(Screen.Home, "已安装 v" + Metadata.Version, "已连接就不用重装。连不上时可修复。", "", "检查并修复");
                    else
                        Page(Screen.Home, "更新 YQ视频下载器", plan.TestBuild
                            ? "测试版    →    正式版 v" + Metadata.Version
                            : "当前 v" + plan.Previous + "    →    新版 v" + Metadata.Version,
                            "在原目录更新，无需卸载", "更新到 v" + Metadata.Version);
                    Text("Advice", legacy ? "请先完成下载，记下保存位置，再退出浏览器。" : "暂停下载，退出检索结果，关闭所有 YQ 弹窗和侧边栏。");
                    Text("Notice", legacy ? "旧设置和续传进度可能无法保留。更新后要重新加载扩展。"
                        : repair ? "修复后，在浏览器中重新加载 YQ。" : "保留设置和下载记录。每次更新后都要重新加载 YQ。");
                }
                Part<Border>("AdviceBox").Background = new SolidColorBrush(legacy ? Color.FromRgb(255,244,229) : Color.FromRgb(246,247,249));
                location.IsReadOnly = plan.Existing;
                Show("LocationTitle", !plan.Existing);
                Show("BrowseLocation", !plan.Existing);
                Show("ResetLocation", !plan.Existing);
                Show("LocationToggle", plan.Existing);
                ToggleLocation(!plan.Existing);
                if (plan.Existing)
                {
                    location.Text = plan.Root;
                    Show("StorageChecks", true);
                    Show("LocationHint", false);
                    Show("LocationError", false);
                    System.Windows.Automation.AutomationProperties.SetHelpText(location, "更新或修复将使用原安装目录。");
                }
                else
                {
                    defaultLocation = plan.Root;
                    location.Text = retryLocation ?? defaultLocation;
                    CheckLocation();
                }
            }
            catch (Exception e)
            {
                Failed(e);
                // 已确认同版本的安装目录时，即使暂时无法修复，也可只查看浏览器操作。
                if (screen == Screen.Retry && plan != null && operation == "修复")
                {
                    Text("Footer", "");
                    Show("GuideOnly", true);
                }
            }
        }

        void Failed(Exception error)
        {
            bool blocked = error is InvalidDataException || error is InstallBlocked;
            string reason = error.Message;
            if (error is UnauthorizedAccessException)
                reason = "无法访问安装目录，请检查文件夹的读写权限。\n" + reason;
            else if (error is IOException && (error.HResult & 0xffff) == 32)
                reason = "文件正在使用中。请暂停下载，退出使用 YQ 的浏览器后重试。";
            else if (!(error is IOException) && !(error is InvalidDataException))
                reason = "请检查原目录的扩展清单与本地组件是否完整。\n" + reason;
            Page(blocked ? Screen.Blocked : Screen.Retry, operation + "未完成", reason,
                 blocked ? "请保留原安装目录" : "处理后可重试", blocked ? "关闭" : "重新检查");
        }

        void Progress(int percent, string message)
        {
            Text("Status", message);
            Text("Percent", percent + "%");
            var fill = Part<Border>("Fill");
            fill.Width = ((FrameworkElement)fill.Parent).ActualWidth * percent / 100;
            if (percent >= 83)
            {
                cancel.Token.ThrowIfCancellationRequested();
                committing = true;
                Btn("CloseButton").IsEnabled = false;
                Text("Footer", "正在应用更改，请稍候");
            }
        }

        // WPF 在主线程更新状态，校验与解压在工作线程上运行。写入阶段不得中途退出。
        public async Task Advance()
        {
            if (cancel != null) return;
            if (screen == Screen.Help) { Guide(adding); return; }
            if (screen == Screen.Retry) { Prepare(); return; }
            if (screen != Screen.Home) { View.Close(); return; }
            if (!plan.Existing)
            {
                // 选择位置期间也可能通过 ZIP 完成了安装。此时重新展示原目录操作，不能新建第二份。
                Plan latest;
                try { latest = detect(); }
                catch (Exception e) { Failed(e); return; }
                if (latest.Existing) { Prepare(latest); return; }
                if (!CheckLocation()) { Part<TextBox>("Location").Focus(); return; }
            }
            committing = false;
            cancel = new CancellationTokenSource();
            Page(Screen.Working, "正在" + operation + " YQ", "请保持此窗口打开。", "", operation + "中…");
            Progress(0, "正在准备");
            try
            {
                await Task.Run(() => Install.Run(plan, (percent, message) =>
                    View.Dispatcher.Invoke(() => Progress(percent, message)), cancel.Token, register));
                done = true;
                Guide(!plan.Existing);
            }
            catch (OperationCanceledException) { }
            catch (Exception e) { Failed(e); }
            finally
            {
                bool close = cancel.IsCancellationRequested;
                cancel.Dispose();
                cancel = null;
                if (close) View.Close();
            }
        }

        // 浏览器端的状态由用户确认。原安装记录只决定默认显示哪一种引导。
        void Guide(bool add)
        {
            adding = add;
            string browser = edge ? "Edge" : "Chrome";
            Page(Screen.Guide, "", "", "", "我已确认连接");
            Text("Ready", done ? "电脑端已" + operation : "浏览器设置");
            Show("ReadyIcon", done);
            Btn("Chrome").Tag = edge ? null : "selected";
            Btn("Edge").Tag = edge ? "selected" : null;
            Text("GuideTitle", "在 " + browser + " 中" + (add ? "添加 YQ" : "重新加载 YQ"));
            Text("Frequency", add ? "每个浏览器个人资料只需添加一次。"
                : "每次更新或修复后，请在使用 YQ 的浏览器和个人资料里分别操作。");
            Text("Manager", "打开扩展管理，开启「" + (edge ? "开发人员模式" : "开发者模式") + "」");
            Text("Route", edge ? "右上角  …  →  扩展  →  管理扩展" : "右上角  ⋮  →  扩展程序  →  管理扩展程序");
            Part<TextBox>("Address").Text = edge ? "edge://extensions" : "chrome://extensions";
            Text("PasteAddress", "粘贴到 " + browser + " 地址栏，按回车。");
            ToggleAddress(false);
            Show("AddPanel", add);
            Show("ReloadPanel", !add);
            Show("ChromeReload", !edge);
            Show("EdgeReload", edge);
            Part<TextBox>("FolderPath").Text = plan.Extension;
            Text("LoadGuide", add ? "复制路径，再点「" + (edge ? "加载解压缩" : "加载已解压的扩展程序") + "」"
                : "找到 YQ视频下载器，点「重新加载」");
            Text("LoadHint", add ? "在「文件夹」栏按 Ctrl + V 粘贴，再点「选择文件夹」。"
                : "已显示 v" + Metadata.Version + " 也要点一次。请勿移除扩展。");
            Text("CheckGuide", add ? "在浏览器的「扩展」菜单里点「YQ视频下载器」。"
                : "有未完成的下载？先在原个人资料的普通窗口打开 YQ。");
            Btn("SwitchGuide").Content = add ? "已有 YQ？查看重新加载步骤" : "找不到 YQ？查看添加步骤";
            ResetCopy();
        }
    }
}

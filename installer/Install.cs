using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.IO.Compression;
using System.Linq;
using System.Security.Cryptography;
using System.Text;
using System.Text.RegularExpressions;
using System.Threading;
using System.Threading.Tasks;
using System.Web.Script.Serialization;
using Microsoft.Win32;

namespace YQSetup
{
    // 计划只保存安装位置和原版本。注册表内容不能指定要执行的命令。
    public sealed class Plan
    {
        public readonly string Root;
        public readonly Version Previous;
        public readonly bool TestBuild;
        public string Extension { get { return Path.Combine(Root, "extension"); } }
        public bool Existing { get { return Previous != null; } }

        internal Plan(string root, Version previous, bool testBuild = false)
        {
            Root = root;
            Previous = previous;
            TestBuild = testBuild;
        }
    }

    // 再次检查无法解决的版本或目录冲突，保留现场并让用户退出。
    public sealed class InstallBlocked : IOException
    {
        public InstallBlocked(string message) : base(message) { }
        public InstallBlocked(string message, Exception cause) : base(message, cause) { }
    }

    public static class Install
    {
        const string Host = "io.yq.video_batch";
        const string Identity = "lbejlpnolbjlimbdplmfjokcigkgepkd";
        static readonly StringComparer Paths = StringComparer.OrdinalIgnoreCase;
        static readonly string[] Browsers = { @"Google\Chrome", @"Microsoft\Edge" };
        static readonly Version Current = new Version(Metadata.Version);

        public static Plan Detect()
        {
            var registered = new List<string>();
            foreach (string browser in Browsers)
            {
                using (var key = Registry.CurrentUser.OpenSubKey(@"Software\" + browser + @"\NativeMessagingHosts\" + Host))
                {
                    if (key == null) continue;
                    var value = key.GetValue("", null, RegistryValueOptions.DoNotExpandEnvironmentNames);
                    if (value == null) continue;
                    if (key.GetValueKind("") != RegistryValueKind.String)
                        throw new IOException("YQ 的浏览器注册项格式异常。请检查原安装目录并重试。");
                    registered.Add((string)value);
                }
            }
            string local = Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData);
            return Discover(Path.Combine(local, "Programs", "YQVideoDownloader"), registered);
        }

        // 拒绝远程路径、目录联接和符号链接。只有明确不存在的路径才可按新文件处理。
        static bool Check(string path)
        {
            if (!Regex.IsMatch(path, @"^[A-Za-z]:\\") || path.IndexOf(':', 2) >= 0 ||
                !Paths.Equals(path, Path.GetFullPath(path)) || new DriveInfo(path.Substring(0, 3)).DriveType == DriveType.Network)
                throw new IOException("请使用本机磁盘上的普通文件夹。");
            bool exists = false;
            for (string item = path; item != null; item = Path.GetDirectoryName(item))
            {
                try
                {
                    if ((File.GetAttributes(item) & FileAttributes.ReparsePoint) != 0)
                        throw new IOException("安装路径包含链接或重定向。请检查文件夹。");
                    if (item == path) exists = true;
                }
                catch (FileNotFoundException) { }
                catch (DirectoryNotFoundException) { }
            }
            return exists;
        }

        static Dictionary<string, object> Json(string file)
        {
            if (!Check(file) || new FileInfo(file).Length > 262144)
                throw new IOException("无法核实原安装文件，请先检查原目录。\n" + file);
            return new JavaScriptSerializer().Deserialize<Dictionary<string, object>>(File.ReadAllText(file, Encoding.UTF8));
        }

        static void ValidateHost(string file)
        {
            var data = Json(file);
            var origins = data["allowed_origins"] as System.Collections.IList;
            if ((string)data["name"] != Host || (string)data["type"] != "stdio" ||
                !Paths.Equals((string)data["path"], Path.Combine(Path.GetDirectoryName(file), "VideoBatch.exe")) ||
                origins == null || origins.Count != 1 || (string)origins[0] != "chrome-extension://" + Identity + "/")
                throw new IOException("本地组件清单与安装位置不符。请检查原安装目录。");
        }

        // 正式版从 v1.0.0 起始终带 version_name。只识别首发前确实使用过的无标记测试包，
        // 不按整个版本区间放行，以免同号的后续正式版被较早的安装包覆盖。
        static bool IsTestBuild(Dictionary<string, object> manifest, Version version)
        {
            if (manifest.ContainsKey("version_name") || version.Major != 1 || version.Revision != -1 || version.Build < 0)
                return false;
            switch (version.Minor)
            {
                case 3: return version.Build == 4;
                case 4: return version.Build <= 2;
                case 5: return version.Build == 0;
                case 6: return version.Build <= 1;
                case 7: return version.Build <= 6;
                default: return false;
            }
        }

        static Plan VerifyOwner(string root)
        {
            var manifest = Json(Path.Combine(root, @"extension\manifest.json"));
            using (var hash = SHA256.Create())
            {
                var key = Convert.FromBase64String((string)manifest["key"]);
                var id = Hex(hash.ComputeHash(key)).Substring(0, 32).Select(c => (char)('a' + Convert.ToInt32(c.ToString(), 16)));
                if (new string(id.ToArray()) != Identity || (string)manifest["name"] != "YQ视频下载器")
                    throw new IOException("安装位置已有其他扩展。为保护原文件，已停止安装。");
            }
            var version = new Version((string)manifest["version"]);
            bool testBuild = IsTestBuild(manifest, version);
            if (!testBuild && version > Current)
                throw new InstallBlocked("已安装更高版本。请继续使用现有版本，或获取更新的安装包。");
            return new Plan(root, version, testBuild);
        }

        public static Plan Discover(string fallback, IEnumerable<string> registrations)
        {
            string root = null;
            foreach (string file in registrations.Where(s => !String.IsNullOrEmpty(s)).Distinct(Paths))
            {
                if (!file.EndsWith(@"\native\" + Host + ".json", StringComparison.OrdinalIgnoreCase))
                    throw new IOException("YQ 的浏览器注册项指向未知文件，请检查原安装目录。");
                bool present = Check(file);
                string candidate = Path.GetDirectoryName(Path.GetDirectoryName(file));
                // 自选的安装盘暂时离线时，不能把仍然有效的注册记录当成已卸载。
                if (!present && !new DriveInfo(Path.GetPathRoot(file)).IsReady)
                    throw new IOException("原安装盘暂时不可用。请连接磁盘后重新检查。\n" + candidate);
                // 注册仍在但本机清单丢失时，依据原扩展身份修复，避免新建第二份安装。
                if (!present && !Check(Path.Combine(candidate, @"extension\manifest.json"))) continue;
                if (root != null && !Paths.Equals(root, candidate))
                    throw new InstallBlocked("Chrome 和 Edge 使用不同的 YQ 目录。请保留两份目录，先确认原安装位置。");
                root = candidate;
            }
            bool registered = root != null;
            root = root ?? fallback;
            if (!Check(root)) return new Plan(root, null);
            string host = Path.Combine(root, @"native\" + Host + ".json");
            if (Check(host)) ValidateHost(host);
            // 默认位置被无关文件占用时仍要让首次安装者改选目录，不能将该位置当成已有安装。
            else if (!registered && !Check(Path.Combine(root, @"extension\manifest.json")))
                return new Plan(root, null);
            return VerifyOwner(root);
        }

        // 只允许在首装时更换目标。绝不通过自选目录里的文件推断“原地更新”并覆盖它们。
        internal static Plan SelectLocation(Plan detected, string input)
        {
            if (detected.Existing) throw new InstallBlocked("更新和修复必须使用原安装目录。");
            return new Plan(NormalizeLocation(input), null);
        }

        static string NormalizeLocation(string input)
        {
            string path = (input ?? "").Trim();
            if (path.Length >= 2 && path[0] == '"' && path[path.Length - 1] == '"')
                path = path.Substring(1, path.Length - 2);
            path = path.Replace('/', '\\').TrimEnd('\\');
            if (!Regex.IsMatch(path, @"^[A-Za-z]:\\.+$"))
                throw new IOException(@"请输入本机文件夹的完整路径，例如 E:\YQVideoDownloader。");
            foreach (string part in path.Substring(3).Split('\\'))
            {
                if (part.Length == 0 || part.EndsWith(".") || part.EndsWith(" ") ||
                    part.IndexOfAny(Path.GetInvalidFileNameChars()) >= 0 ||
                    Regex.IsMatch(part, @"^(CON|PRN|AUX|NUL|COM[1-9¹²³]|LPT[1-9¹²³]|CONIN\$|CONOUT\$) *(?:\.|$)",
                        RegexOptions.IgnoreCase | RegexOptions.CultureInvariant))
                    throw new IOException("安装路径中有无效的文件夹名称。请更改路径或点击「浏览」选择文件夹。");
            }
            return path;
        }

        internal static string PickerStart(string input)
        {
            try
            {
                string path = NormalizeLocation(input);
                Check(path);
                while (path != null && !Directory.Exists(path)) path = Path.GetDirectoryName(path);
                return path;
            }
            catch (IOException) { return null; }
            catch (UnauthorizedAccessException) { return null; }
            catch (ArgumentException) { return null; }
            catch (NotSupportedException) { return null; }
        }

        static void CheckNewFolder(string root)
        {
            if (Path.GetDirectoryName(root) == null) throw new IOException("请在磁盘内选择一个空文件夹。");
            // 为暂存文件也留出路径长度。过长的路径须在创建任何目录之前提示。
            Path.GetFullPath(Path.Combine(root, @".yq-0000000000000000\new\extension\icons\yq-crimson-a1-small.svg"));
            if (Check(root))
            {
                if (!Directory.Exists(root)) throw new IOException("这里已有同名文件，请换一个安装目录。");
                if (Directory.EnumerateFileSystemEntries(root).Any())
                    throw new IOException("此文件夹已有内容。请选择空文件夹，或输入新的子目录。");
                ProbeWrite(root);
            }
            else
            {
                for (string parent = Path.GetDirectoryName(root); parent != null; parent = Path.GetDirectoryName(parent))
                {
                    if (File.Exists(parent)) throw new IOException("上级路径中包含文件，请改选文件夹。");
                    if (Directory.Exists(parent)) break;
                }
            }
        }

        static string Hex(byte[] data)
        {
            return BitConverter.ToString(data).Replace("-", "").ToLowerInvariant();
        }

        static string Digest(Stream file)
        {
            using (var hash = SHA256.Create()) return Hex(hash.ComputeHash(file));
        }

        static string Digest(string file)
        {
            using (var stream = File.OpenRead(file)) return Digest(stream);
        }

        // 先核验内嵌 ZIP，再读取其中的文件清单。只向本次新建的临时目录写入。
        static Dictionary<string, string> Extract(string root, string stage, List<string> changed,
                                                    Action<int, string> report, CancellationToken stop)
        {
            var hashes = new Dictionary<string, string>(Paths);
            using (var payload = typeof(Install).Assembly.GetManifestResourceStream("payload.zip"))
            {
                if (payload == null || Digest(payload) != Metadata.ArchiveHash)
                    throw new InvalidDataException("安装包不完整，请重新获取安装程序。");
                payload.Position = 0;
                using (var archive = new ZipArchive(payload, ZipArchiveMode.Read, false, Encoding.UTF8))
                {
                    const string list = "SHA256SUMS.txt";
                    var checks = archive.GetEntry(list);
                    using (var input = checks.Open()) hashes.Add(list, Digest(input));
                    using (var lines = new StreamReader(checks.Open(), Encoding.UTF8))
                    {
                        string line;
                        while ((line = lines.ReadLine()) != null)
                        {
                            if (!Regex.IsMatch(line, @"^[0-9a-f]{64}  [\w./-]+$") ||
                                line.Substring(66).Split('/').Any(s => s == "" || s.EndsWith(".")))
                                throw new InvalidDataException("安装文件清单格式不正确。");
                            hashes.Add(line.Substring(66), line.Substring(0, 64));
                        }
                    }
                    if (hashes.Count != archive.Entries.Count) throw new InvalidDataException("安装文件数量不符。");
                    long bytes = 0;
                    int percent = 4;
                    var buffer = new byte[131072];
                    foreach (var pair in hashes)
                    {
                        stop.ThrowIfCancellationRequested();
                        // 同版修复直接核验磁盘文件，只有缺失或有变化的文件才解压。
                        string existing = Path.Combine(root, pair.Key.Replace('/', '\\'));
                        var entry = archive.GetEntry(pair.Key);
                        if (Check(existing) && Digest(existing) == pair.Value)
                        {
                            bytes += entry.Length;
                            report(percent = 5 + (int)(bytes * 70 / Metadata.Size), "正在校验已安装的文件");
                            continue;
                        }
                        changed.Add(pair.Key);
                        string target = Path.Combine(stage, pair.Key);
                        Directory.CreateDirectory(Path.GetDirectoryName(target));
                        using (var input = entry.Open())
                        using (var output = new FileStream(target, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                        {
                            int n;
                            while ((n = input.Read(buffer, 0, buffer.Length)) > 0)
                            {
                                stop.ThrowIfCancellationRequested();
                                output.Write(buffer, 0, n);
                                bytes += n;
                                int next = 5 + (int)(bytes * 70 / Metadata.Size);
                                if (next > percent) report(percent = next, "正在解压并校验安装文件");
                            }
                        }
                        if (Digest(target) != pair.Value) throw new InvalidDataException("文件校验失败，请重新安装。\n" + pair.Key);
                    }
                    if (bytes != Metadata.Size) throw new InvalidDataException("解压后的文件大小不符。");
                }
            }
            return hashes;
        }

        // 进程仅启动刚验过的本地组件；两个输出流同时读取，避免错误输出堵塞。
        public static void Register(string root)
        {
            string native = Path.Combine(root, "native");
            var info = new ProcessStartInfo(Path.Combine(native, "VideoBatch.exe"), "--install") {
                UseShellExecute = false, CreateNoWindow = true, WorkingDirectory = native,
                RedirectStandardOutput = true, RedirectStandardError = true,
                StandardOutputEncoding = Encoding.UTF8, StandardErrorEncoding = Encoding.UTF8
            };
            using (var process = Process.Start(info))
            {
                Task<string> errors = process.StandardError.ReadToEndAsync();
                string output = process.StandardOutput.ReadToEnd();
                process.WaitForExit();
                string message = errors.Result.Trim();
                if (process.ExitCode != 0)
                    throw new IOException(message == "" ? "本地组件注册失败。请关闭 YQ 后重试。" : message);
                if (!output.Contains("本地组件已就绪")) throw new IOException("本地组件未确认安装成功，请重试。");
            }
        }

        // 只处理本次新建的暂存树，不跟随目录链接。回滚遇阻时完整保留以便恢复。
        static void ClearStage(string stage)
        {
            if (!Directory.Exists(stage) || !Check(stage)) return;
            foreach (string file in Directory.GetFiles(stage))
                if (Check(file)) File.Delete(file);
            foreach (string dir in Directory.GetDirectories(stage)) ClearStage(dir);
            Directory.Delete(stage, false);
        }

        // 只独占新建随机空文件，关闭句柄时由系统移除。预检不创建下载目录或触碰已有文件。
        static void ProbeWrite(string directory)
        {
            string probe = Path.Combine(directory, ".yq-check-" + Guid.NewGuid().ToString("N"));
            using (new FileStream(probe, FileMode.CreateNew, FileAccess.Write, FileShare.None, 1, FileOptions.DeleteOnClose)) { }
        }

        // 仅对共享冲突和文件锁重试，整个回滚共用等待上限。持续占用时保留备份。
        static void Restore(Action undo, Stopwatch elapsed)
        {
            for (;;)
            {
                try { undo(); return; }
                catch (IOException e)
                {
                    int code = e.HResult & 0xffff;
                    if ((code != 32 && code != 33) || elapsed.ElapsedMilliseconds >= 1500) throw;
                    Thread.Sleep(75);
                }
            }
        }

        public static void Preflight(Plan plan)
        {
            if (!plan.Existing) CheckNewFolder(plan.Root);
            if (!Directory.Exists(@"D:\")) throw new IOException("没有找到 D 盘。请连接可写的 D 盘，YQ 需要用它保存续传文件。");
            long free;
            try { free = new DriveInfo(Path.GetPathRoot(plan.Root)).AvailableFreeSpace; }
            catch (IOException e) { throw new IOException("无法读取安装盘空间，请检查磁盘是否可用。", e); }
            catch (UnauthorizedAccessException e) { throw new IOException("无法读取安装盘空间，请检查访问权限。", e); }
            long required = Math.Max(320000000L, Metadata.Size + 16L * 1024 * 1024);
            if (free < required)
                throw new IOException("安装盘空间不足，请预留至少 " + ((required + 999999) / 1000000) + " MB 可用空间。");

            const string downloads = @"D:\YQ_Downloads";
            const string resume = downloads + @"\.temp";
            try
            {
                // 与本地组件检查相同的目录。已有下载目录时不要求 D 盘根目录的写入权限。
                if (!Check(downloads)) { ProbeWrite(@"D:\"); return; }
                ProbeWrite(downloads);
                if (Check(resume)) ProbeWrite(resume);
            }
            catch (UnauthorizedAccessException e) { throw new IOException("D 盘不可写，请检查下载和续传目录的写入权限。", e); }
            catch (IOException e) { throw new IOException(@"D 盘不可写，请检查磁盘和 D:\YQ_Downloads 目录。", e); }
        }

        public static void Run(Plan plan, Action<int, string> report, CancellationToken stop, Action<string> register)
        {
            string root = plan.Root;
            report(1, "正在检查安装位置");
            Preflight(plan);
            if (plan.Existing)
            {
                Plan found = VerifyOwner(root);
                if (found.Previous != plan.Previous || found.TestBuild != plan.TestBuild)
                    throw new IOException("原版本已变化，请重新打开安装向导。");
            }
            Directory.CreateDirectory(root);
            if (!Check(root) || (!plan.Existing && Directory.EnumerateFileSystemEntries(root).Any()))
                throw new IOException("安装位置已变化，请重新检查或改选空文件夹。");
            string stage = Path.Combine(root, ".yq-" + Guid.NewGuid().ToString("N").Substring(0, 16));
            if (Check(stage)) throw new IOException("无法创建本次安装的临时目录，请重试。");
            Directory.CreateDirectory(stage);
            bool keep = false;
            var restore = new Stack<Action>();
            try
            {
                report(3, "正在验证安装包");
                string next = Path.Combine(stage, "new");
                var changed = new List<string>();
                var hashes = Extract(root, next, changed, report, stop);
                stop.ThrowIfCancellationRequested();
                report(83, "正在安装扩展和下载工具");
                // 所有修改都在同一卷完成，未变化的文件、下载记录与清单外文件不参与替换。
                foreach (string folder in new[] { "extension", @"extension\icons", "native", "licenses" })
                {
                    string path = Path.Combine(root, folder);
                    if (Check(path)) continue;
                    Directory.CreateDirectory(path);
                    restore.Push(delegate { Directory.Delete(path, false); });
                }
                foreach (string name in changed)
                {
                    string from = Path.Combine(next, name), to = Path.Combine(root, name.Replace('/', '\\'));
                    if (Check(to))
                    {
                        if (!plan.Existing) throw new IOException("安装目录出现同名文件，请检查后重试。");
                        string backup = Path.Combine(stage, "previous", name);
                        Directory.CreateDirectory(Path.GetDirectoryName(backup));
                        File.Replace(from, to, backup);
                        restore.Push(delegate { File.Replace(backup, to, null); });
                    }
                    else
                    {
                        File.Move(from, to);
                        restore.Push(delegate { File.Move(to, from); });
                    }
                }
                report(90, "正在配置 Chrome 和 Edge 的本地组件");
                using (var host = File.OpenRead(Path.Combine(root, @"native\VideoBatch.exe")))
                {
                    if (Digest(host) != hashes["native/VideoBatch.exe"])
                        throw new IOException("本地程序校验失败。请重新获取安装程序。");
                    register(root);
                }
            }
            catch (Exception failure)
            {
                var elapsed = Stopwatch.StartNew();
                while (restore.Count > 0)
                {
                    try { Restore(restore.Pop(), elapsed); }
                    catch { keep = true; }
                }
                if (keep) throw new InstallBlocked("部分文件未能还原，请保留以下目录以便恢复。\n" + stage + "\n" + failure.Message, failure);
                throw;
            }
            finally
            {
                if (!keep)
                {
                    try { ClearStage(stage); }
                    catch (IOException) { }
                    catch (UnauthorizedAccessException) { }
                }
            }
            report(100, "本地组件已就绪");
        }
    }
}

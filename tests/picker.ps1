# Windows 原生目录选择框的交互检查。默认模拟取消，显式传入 -TestSelection 才测试选中并恢复默认。
param([Parameter(Mandatory,ParameterSetName='Installed')][string]$Native,
      [Parameter(Mandatory,ParameterSetName='Isolated')][string]$Session,
      [string]$Capture,[switch]$TestSelection)
$ErrorActionPreference='Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
# 在内存中编译窗口探针，用系统接口读取标题、归属窗口、DPI 和图标，并只向匹配的控件发送操作。
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
using System.Collections.Generic;
using System.Text;
public static class PickerProbe {
    delegate bool Visitor(IntPtr w, IntPtr l);
    [DllImport("user32.dll")] static extern bool EnumWindows(Visitor cb,IntPtr data);
    [DllImport("user32.dll")] static extern bool EnumChildWindows(IntPtr w,Visitor cb,IntPtr data);
    [DllImport("user32.dll",CharSet=CharSet.Unicode)] static extern int GetClassName(IntPtr w,StringBuilder s,int n);
    [DllImport("user32.dll",CharSet=CharSet.Unicode,EntryPoint="SendMessageW")]
    static extern IntPtr SendText(IntPtr w,int msg,IntPtr wp,string text);
    public static bool SelectFolder(IntPtr dialog, string path) {
        var edits = new List<IntPtr>();
        EnumChildWindows(dialog,(w,l)=>{
            var name = new StringBuilder(64);
            GetClassName(w,name,64);
            if(name.ToString()=="Edit" && IsWindowVisible(w) && IsWindowEnabled(w)) edits.Add(w);
            return true;
        },IntPtr.Zero);
        return edits.Count==1 && SendText(edits[0],12,IntPtr.Zero,path)!=IntPtr.Zero &&
            PostMessage(dialog,0x111,(IntPtr)1,IntPtr.Zero);
    }
    [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
    [DllImport("user32.dll",CharSet=CharSet.Unicode)] static extern int GetWindowText(IntPtr w,StringBuilder s,int n);
    [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr w);
    [DllImport("user32.dll")] public static extern bool IsWindowEnabled(IntPtr w);
    [DllImport("user32.dll")] public static extern IntPtr GetWindow(IntPtr w,int what);
    [DllImport("user32.dll")] public static extern IntPtr GetDlgItem(IntPtr w,int id);
    [DllImport("user32.dll")] public static extern int GetWindowLong(IntPtr w,int what);
    [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr w,int msg,IntPtr wp,IntPtr lp);
    [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr w,int msg,IntPtr wp,IntPtr lp);
    [DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr w,IntPtr hdc,int flags);
    [DllImport("user32.dll")] public static extern uint GetDpiForWindow(IntPtr w);
    [DllImport("user32.dll")] static extern IntPtr GetWindowDpiAwarenessContext(IntPtr w);
    [DllImport("user32.dll")] static extern bool AreDpiAwarenessContextsEqual(IntPtr a,IntPtr b);
    public static bool IsPerMonitorV2(IntPtr w) {
        var perMonitorV2 = new IntPtr(-4); // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
        return AreDpiAwarenessContextsEqual(GetWindowDpiAwarenessContext(w),perMonitorV2);
    }
    public static IntPtr[] Visible(int process) {
        var list=new List<IntPtr>();
        EnumWindows((w,l)=>{uint id;GetWindowThreadProcessId(w,out id);
            if (id==process && IsWindowVisible(w)) list.Add(w);return true;},IntPtr.Zero);
        return list.ToArray();
    }
    public static string Title(IntPtr w) {
        var s=new StringBuilder(256);
        GetWindowText(w,s,256);
        return s.ToString();
    }
}
"@
# 隔离模式复用打开目录测试的临时会话，不依赖已安装的主机，也不会读写当前用户的偏好。
if ($Session) {
    $binary=(Resolve-Path -LiteralPath $Session).ProviderPath
} else {
    $config=Get-Content -LiteralPath (Join-Path $Native 'io.yq.video_batch.json') -Raw -Encoding utf8 | ConvertFrom-Json
    if ($config.path -ne (Join-Path $Native 'VideoBatch.exe')) {throw 'Unexpected native host'}
    $binary=$config.path
}
$owner=[Windows.Forms.Form]::new()
$owner.Text='YQ'
$owner.ShowInTaskbar=$false
$owner.Width=360
$owner.Height=120
$owner.StartPosition='CenterScreen'
$owner.Show()
# 等待本地消息期间持续处理窗体事件，防止所有者窗口失去响应使模态对话框卡住。
function Invoke-UiTick {
    [Windows.Forms.Application]::DoEvents()
    Start-Sleep -Milliseconds 35
}
Invoke-UiTick
# 模仿浏览器传入来源和父窗口句柄。用重定向的标准输入输出交换二进制帧，不解析控制台文本。
$start=[Diagnostics.ProcessStartInfo]::new()
$start.FileName=$binary
$start.UseShellExecute=$false
$start.CreateNoWindow=$true
$start.RedirectStandardInput=$true
$start.RedirectStandardOutput=$true
if ($Session) {
    $start.ArgumentList.Add('-test.run=^TestOpenFolderSession$')
    $start.Environment['YQ_TEST_FOLDER_OWNER']=$owner.Handle.ToInt64().ToString()
} else {
    $start.ArgumentList.Add($config.allowed_origins[0])
    $start.ArgumentList.Add('--parent-window='+$owner.Handle.ToInt64())
}
$proc=[Diagnostics.Process]::Start($start)
$reader=[IO.BinaryReader]::new($proc.StandardOutput.BaseStream)
$writer=[IO.BinaryWriter]::new($proc.StandardInput.BaseStream)
# 先取四字节长度，再按字节数读取 JSON，等待超时时直接报告失败。
function Read-HostFrame {
    $deadline=[DateTime]::UtcNow.AddSeconds(5)
    $header=[byte[]]::new(4)
    $read=$reader.BaseStream.ReadAsync($header,0,4)
    while(!$read.IsCompleted -and [DateTime]::UtcNow -lt $deadline){Invoke-UiTick}
    if(!$read.IsCompleted -or $read.Result -ne 4){throw 'no response'}
    $n=[BitConverter]::ToUInt32($header,0)
    if($n -le 0 -or $n -gt 1048576){throw 'Invalid frame'}
    [Text.Encoding]::UTF8.GetString($reader.ReadBytes($n)) | ConvertFrom-Json
}
$dialog=[IntPtr]::Zero
try {
    $initial=Read-HostFrame
    if (!$Session -and $initial.needsProfile) {
        # 使用一次性的独立配置，不接管普通窗口旧任务。
        $profile=@{action='profile';id=[guid]::NewGuid().ToString('N');incognito=$true} | ConvertTo-Json -Compress
        $buf=[Text.Encoding]::UTF8.GetBytes($profile)
        $writer.Write([uint32]$buf.Length)
        $writer.Write($buf)
        $writer.Flush()
        $initial=Read-HostFrame
    }
    if($initial.status -ne 'idle'){throw 'Native component busy'}
    if ($Session) {
        $base=[IO.Path]::GetDirectoryName($initial.folder)
        $relative=[IO.Path]::GetRelativePath([IO.Path]::GetTempPath(),$base)
        if ($relative -notmatch '^TestOpenFolderSession\d+\\\d+$' -or [IO.Path]::GetFileName($initial.folder) -cne 'YQ 测试 #1') {
            throw 'Expected an isolated session folder'
        }
        [void][IO.Directory]::CreateDirectory($initial.folder)
        $chosen=Join-Path $base '自选位置 #2'
        $prefPath=Join-Path $base 'YQ\VideoBatch\folder.json'
        if ($TestSelection) { [void][IO.Directory]::CreateDirectory($chosen) }
    }
    $buf=[Text.Encoding]::UTF8.GetBytes('{"action":"choose"}')
    $writer.Write([uint32]$buf.Length)
    $writer.Write($buf)
    $writer.Flush()
    # 只在本次启动的进程中查找指定标题的对话框，给系统创建窗口和延迟设置图标留出时间。
    $deadline=[DateTime]::UtcNow.AddSeconds(7)
    do{
        Invoke-UiTick
        foreach($handle in [PickerProbe]::Visible($proc.Id)) {
            if([PickerProbe]::Title($handle) -ceq '选择视频保存位置'){$dialog=$handle}
        }
    }while($dialog -eq [IntPtr]::Zero -and [DateTime]::UtcNow -lt $deadline)
    if ($dialog -eq [IntPtr]::Zero){throw 'No visible picker dialog'}
    for($i=0;$i -lt 13;$i++){Invoke-UiTick}
    $style=[PickerProbe]::GetWindowLong($dialog,-20)
    $windowDpi=[PickerProbe]::GetDpiForWindow($dialog)
    # 核对窗口归属、模态行为和缩放模式，避免误把独立置顶窗口当作浏览器附属选择框。
    $result=[ordered]@{
        SingleWindow=([PickerProbe]::Visible($proc.Id).Count -eq 1)
        PerMonitorV2=[PickerProbe]::IsPerMonitorV2($dialog)
        ValidWindowDpi=($windowDpi -gt 0)
        OwnedByParent=([PickerProbe]::GetWindow($dialog,4) -eq $owner.Handle)
        ParentDisabled=(![PickerProbe]::IsWindowEnabled($owner.Handle))
        NoTaskbarOverride=(!($style -band 0x40000))
        NoPermanentTopmost=(!($style -band 8))
        CaptionIcon=([PickerProbe]::SendMessage($dialog,0x7f,0,0) -ne [IntPtr]::Zero)
        LargeIcon=([PickerProbe]::SendMessage($dialog,0x7f,1,0) -ne [IntPtr]::Zero)
    }
    # 传入 -Capture 时仅截取目标窗口的标题栏区域，便于人工核对图标和文字。
    if($Capture){
        $bitmap=[Drawing.Bitmap]::new(390,55)
        $g=[Drawing.Graphics]::FromImage($bitmap)
        $dc=$g.GetHdc()
        try {[void][PickerProbe]::PrintWindow($dialog,$dc,2)}
        finally {$g.ReleaseHdc($dc);$g.Dispose()}
        $bitmap.Save($Capture,[Drawing.Imaging.ImageFormat]::Png)
        $bitmap.Dispose()
    }
    # 只在初始位置为默认值时做真实选择测试，防止覆盖既有自选目录。
    if($TestSelection) {
        if($initial.custom -or (!$Session -and $initial.folder -ne 'D:\YQ_Downloads')){throw 'Refusing to change an existing preference'}
        if (!$Session) {
            $chosen=(Resolve-Path -LiteralPath "$PSScriptRoot\..\.build").ProviderPath
            $prefPath=Join-Path $env:LOCALAPPDATA 'YQ\VideoBatch\folder.json'
        }
        if(![PickerProbe]::SelectFolder($dialog,$chosen)){throw 'No unambiguous input in the test selector'}
        # 输入完整目录后系统可能先执行导航。等待界面稳定，若窗口仍在再按一次确定。
        for($i=0;$i -lt 18;$i++){Invoke-UiTick}
        if([PickerProbe]::Visible($proc.Id) -contains $dialog){
            $ok=[PickerProbe]::GetDlgItem($dialog,1)
            if($ok -eq [IntPtr]::Zero){throw 'No select button'}
            [void][PickerProbe]::PostMessage($ok,0xf5,0,0)
        }
    } else {
        [void][PickerProbe]::PostMessage($dialog,0x10,0,0)
    }
    $final=Read-HostFrame
    $dialog=[IntPtr]::Zero
    $result.ParentRestored=[PickerProbe]::IsWindowEnabled($owner.Handle)
    # 同时核对组件返回值与磁盘偏好，再通过正常命令恢复默认目录。
    if($TestSelection) {
        $pref=Get-Content -LiteralPath $prefPath -Encoding utf8 -Raw | ConvertFrom-Json
        $result.ChoiceSaved=($final.folder -eq $chosen -and $final.custom -and $pref -eq $chosen)
        $buf=[Text.Encoding]::UTF8.GetBytes('{"action":"defaultFolder"}')
        $writer.Write([uint32]$buf.Length)
        $writer.Write($buf)
        $writer.Flush()
        $default=Read-HostFrame
        $result.DefaultRestored=($default.folder -eq $initial.folder -and !$default.custom -and !$default.warning)
    } else {
        $result.CancelKeepsFolder=($initial.folder -eq $final.folder -and !$final.warning)
    }
    [pscustomobject]($result + @{WindowDpi=$windowDpi}) | Format-List
    if($result.Values -contains $false){throw 'Picker UI check failed'}
} finally {
    # 失败路径也要关闭本次测试创建的对话框、通信流和所有者窗口。
    if($dialog -ne [IntPtr]::Zero){[void][PickerProbe]::PostMessage($dialog,0x10,0,0)}
    $proc.StandardInput.Close()
    $owner.Close()
    $owner.Dispose()
    if(!$proc.WaitForExit(3000)){$proc.Kill()}
    $proc.Dispose()
}

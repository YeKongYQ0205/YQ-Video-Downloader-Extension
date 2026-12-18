# 用专用窗体模拟浏览器。只操作本次测试进程创建的临时目录窗口。
param([Parameter(Mandatory)][string]$Session,
      [ValidateSet('new','reuse','minimized','normal')][string]$Case='new',
      [switch]$HoldFocus,[switch]$Indirect)
$ErrorActionPreference='Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class ExplorerProbe {
    [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] public static extern bool LockSetForegroundWindow(int code);
    [DllImport("user32.dll")] public static extern bool ShowWindowAsync(IntPtr hwnd,int state);
    [DllImport("user32.dll")] public static extern bool IsIconic(IntPtr hwnd);
    [DllImport("user32.dll")] public static extern int GetWindowLong(IntPtr hwnd,int index);
    [DllImport("user32.dll")] static extern IntPtr GetWindow(IntPtr hwnd,int command);
    public static bool Above(IntPtr target,IntPtr browser) {
        for(int i=0;i<512;i++){
            browser=GetWindow(browser,3); // GW_HWNDPREV
            if(browser==IntPtr.Zero) return false;
            if(browser==target) return true;
        }
        return false;
    }
}
'@
function Invoke-UiTick {
    [Windows.Forms.Application]::DoEvents()
    Start-Sleep -Milliseconds 25
}
$shell = New-Object -ComObject Shell.Application
$existing=@($shell.Windows() | ForEach-Object { $_.HWND })
function Get-TargetExplorer {
    foreach ($item in $shell.Windows()) {
        try { if ($item.Document.Folder.Self.Path -eq $folder) { return $item } } catch {}
    }
}
$owner=[Windows.Forms.Form]::new()
$owner.Text='YQ - 打开目录测试'
$owner.ShowInTaskbar=$false
$owner.Show()
$start=[Diagnostics.ProcessStartInfo]::new()
$start.FileName=(Resolve-Path -LiteralPath $Session).ProviderPath
if($Indirect){
    # 模拟浏览器经 cmd.exe 启动本地组件，测试进程不能依赖前台窗体直接启动它。
    $testName=[IO.Path]::GetFileName($start.FileName)
    if($testName -notmatch '^[a-zA-Z0-9._-]+\.exe$'){throw 'Use a simple test executable name'}
    $start.WorkingDirectory=[IO.Path]::GetDirectoryName($start.FileName)
    $start.FileName=$env:ComSpec
    $start.ArgumentList.Add('/d')
    $start.ArgumentList.Add('/c')
    $start.ArgumentList.Add(".\$testName")
}
$start.UseShellExecute=$false
$start.CreateNoWindow=$true
$start.RedirectStandardInput=$true
$start.RedirectStandardOutput=$true
$start.ArgumentList.Add('-test.run=^TestOpenFolderSession$')
$start.Environment['YQ_TEST_FOLDER_OWNER']=$owner.Handle.ToInt64().ToString()
$proc=[Diagnostics.Process]::Start($start)
$reader=[IO.BinaryReader]::new($proc.StandardOutput.BaseStream)
$writer=[IO.BinaryWriter]::new($proc.StandardInput.BaseStream)
$folder=$null
$prior=[IntPtr]::Zero
$locked=$false
try {
    $length=$reader.ReadUInt32()
    if($length -le 0 -or $length -gt 1048576){throw 'Invalid frame'}
    $initial=[Text.Encoding]::UTF8.GetString($reader.ReadBytes($length)) | ConvertFrom-Json
    $folder=$initial.folder
    if($initial.status -ne 'idle' -or !$folder -or (Test-Path -LiteralPath $folder)){throw 'Expected fresh test folder'}
    $body=[Text.Encoding]::UTF8.GetBytes('{"action":"open"}')
    $deadline=[DateTime]::UtcNow.AddSeconds(3)
    do {
        $owner.Activate()
        Invoke-UiTick
    }while([ExplorerProbe]::GetForegroundWindow() -ne $owner.Handle -and [DateTime]::UtcNow -lt $deadline)
    if([ExplorerProbe]::GetForegroundWindow() -ne $owner.Handle){throw 'Test parent not foreground'}
    # 模拟浏览器暂时保留焦点。只在本测试窗体处于前台时生效，不改系统设置。
    if($HoldFocus -or $Case -ne 'normal'){
        $locked=[ExplorerProbe]::LockSetForegroundWindow(1)
        if(!$locked){throw 'Cannot simulate temporary focus lock'}
    }
    if($Case -in 'reuse','minimized'){
        [void][IO.Directory]::CreateDirectory($folder)
        $shell.Open($folder)
        $deadline=[DateTime]::UtcNow.AddSeconds(4)
        do { Invoke-UiTick; $target=Get-TargetExplorer } while(!$target -and [DateTime]::UtcNow -lt $deadline)
        if(!$target -or $target.HWND -in $existing){throw 'No isolated Explorer for test'}
        $prior=[IntPtr]$target.HWND
        if($Case -eq 'minimized'){
            [void][ExplorerProbe]::ShowWindowAsync($prior,6)
            for($i=0;$i -lt 12;$i++){Invoke-UiTick}
            if(![ExplorerProbe]::IsIconic($prior)){throw 'Expected minimized Explorer'}
        }
        if([ExplorerProbe]::GetForegroundWindow() -ne $owner.Handle){throw 'Test parent lost focus during setup'}
    }
    $writer.Write([uint32]$body.Length)
    $writer.Write($body)
    $writer.Flush()
    if($locked -and !$HoldFocus){
        for($i=0;$i -lt 16;$i++){Invoke-UiTick}
        if(![ExplorerProbe]::LockSetForegroundWindow(2)){throw 'Failed to release focus lock'}
        $locked=$false
    }
    # 持续锁定时以实际层级为准，并在旧版两秒重试期结束后再检查一次。
    $after=[DateTime]::UtcNow.AddMilliseconds(2300)
    $deadline=[DateTime]::UtcNow.AddSeconds(4)
    $stable=0
    do {
        Invoke-UiTick
        $target=Get-TargetExplorer
        if(!$target){$stable=0;continue}
        $hwnd=[IntPtr]$target.HWND
        $front=[ExplorerProbe]::GetForegroundWindow()
        if($HoldFocus -and $front -ne $owner.Handle){throw 'Test parent lost focus during locked check'}
        if(![ExplorerProbe]::IsIconic($hwnd) -and [ExplorerProbe]::Above($hwnd,$owner.Handle) -and ($HoldFocus -or $front -eq $hwnd)){
            $stable++
        }else{$stable=0}
    }while(($stable -lt 16 -or ($HoldFocus -and [DateTime]::UtcNow -lt $after)) -and [DateTime]::UtcNow -lt $deadline)
    if($stable -lt 16){throw "Explorer not stable in foreground ($Case)"}
    if($prior -ne [IntPtr]::Zero -and $prior -ne $hwnd){throw 'Expected the same Explorer window'}
    if([ExplorerProbe]::GetWindowLong($hwnd,-20) -band 8){throw 'Unexpected permanent topmost'}
    Write-Output "PASS $Case HoldFocus=$HoldFocus"
} finally {
    if($locked){[void][ExplorerProbe]::LockSetForegroundWindow(2)}
    if($folder){
        foreach($item in $shell.Windows()){
            try { if($item.HWND -notin $existing -and $item.Document.Folder.Self.Path -eq $folder){$item.Quit()} } catch {}
        }
    }
    $proc.StandardInput.Close()
    $owner.Close()
    $owner.Dispose()
    if(!$proc.WaitForExit(4000)){$proc.Kill()}
    $proc.Dispose()
}

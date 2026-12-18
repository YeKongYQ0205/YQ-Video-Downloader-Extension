#requires -Version 7.0
# 从已核验的完整 ZIP 制作 Windows x64 离线安装向导，源码目录无需预先构建 Go 程序。
param(
    [Parameter(Mandatory)][string]$Zip,
    [Parameter(Mandatory)][string]$Output
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$root = Split-Path -Parent $PSScriptRoot
$target = [IO.Path]::GetFullPath($Output, $PWD.ProviderPath)
if (Test-Path -LiteralPath $target) { throw "输出已存在，请更换文件名：$target" }
$framework = Join-Path $env:WINDIR 'Microsoft.NET\Framework64\v4.0.30319'
$compiler = Join-Path $framework 'csc.exe'
if (!(Test-Path -LiteralPath $compiler -PathType Leaf)) { throw '找不到 .NET Framework 64 位 C# 编译器。' }

# 新版发布时，先独立核验 package.ps1 生成的完整包，再更新版本和包内 SHA256SUMS.txt 的摘要。
# 固定清单而非 ZIP 的时间戳或压缩方式，允许对同一组原文件重新压缩。
$manifest = Get-Content -LiteralPath "$root\extension\manifest.json" -Raw -Encoding utf8 | ConvertFrom-Json
$version = $manifest.version
if ($manifest.version_name -cne "v$version") { throw '扩展的显示版本与正式版版本号不一致。' }
$application = [xml](Get-Content -LiteralPath "$PSScriptRoot\app.manifest" -Raw -Encoding utf8)
if ($application.assembly.assemblyIdentity.version -cne "$version.0") { throw '安装向导的清单版本与扩展版本不一致。' }
$trusted = @{
    '1.0.0' = '82d37aa2f1f34f88da36b889eb8aef435f10117bdfd1a7c3bce11b945e21fea9'
    '1.0.1' = 'b905b86358daa2413d61138f0ec804c5d17a82744ad26328ecd25bbd9f20a293'
}
if (!$trusted.ContainsKey($version)) { throw "尚未配置版本 $version 的发行清单摘要。" }

function Get-YQEntryHash($Entry) {
    $stream = $Entry.Open()
    try { (Get-FileHash -InputStream $stream -Algorithm SHA256).Hash.ToLowerInvariant() }
    finally { $stream.Dispose() }
}

function Test-YQPayload($Archive) {
    $list = $Archive.GetEntry('SHA256SUMS.txt')
    if (!$list -or $list.Length -gt 1MB -or (Get-YQEntryHash $list) -cne $trusted[$version]) {
        throw "ZIP 内的校验表与已核验的 v$version 发行版不符。"
    }
    $expected = [Collections.Generic.Dictionary[string,string]]::new([StringComparer]::Ordinal)
    $expected.Add($list.FullName, $trusted[$version])
    $reader = [IO.StreamReader]::new($list.Open(), [Text.Encoding]::UTF8)
    try {
        while ($null -ne ($line = $reader.ReadLine())) {
            if ($line -cnotmatch '^([a-f0-9]{64})  (.+)$') { throw '发行清单格式错误。' }
            $expected.Add($Matches[2], $Matches[1])
        }
    } finally { $reader.Dispose() }
    # 每个路径只接受一次，拒绝缺件、额外文件、重复条目和本机生成的通信配置。
    [long]$size = 0
    foreach ($entry in $Archive.Entries) {
        $name = $entry.FullName
        if (!$expected.ContainsKey($name) -or $name -eq 'native/io.yq.video_batch.json') {
            throw "ZIP 含未许可或重复的条目：$name"
        }
        if ($entry.Length -gt 256MB -or (Get-YQEntryHash $entry) -cne $expected[$name]) {
            throw "ZIP 文件校验失败：$name"
        }
        # manifest.json 也逐字节比对，保证版本、扩展标识、图标与源码一致。
        if ($name.StartsWith('extension/') -and
            (Get-FileHash -LiteralPath (Join-Path $root $name) -Algorithm SHA256).Hash -ne $expected[$name]) {
            throw "发行包与源码不一致：$name"
        }
        [void]$expected.Remove($name)
        $size += $entry.Length
    }
    if ($expected.Count) { throw "ZIP 缺少文件：$($expected.Keys -join '、')" }
    return $size
}

function Write-YQIcon([string]$Path) {
    # 与主程序共用七帧 PNG。ICO 目录中 256 像素用单字节 0 表示。
    $sizes = @(16,24,32,48,64,128,256)
    $writer = [IO.BinaryWriter]::new([IO.File]::Create($Path))
    try {
        $writer.Write([byte[]](0,0,1,0,$sizes.Count,0))
        $offset = 6 + 16 * $sizes.Count
        foreach ($s in $sizes) {
            $edge = $s % 256
            $length = (Get-Item -LiteralPath "$root\extension\icons\$s.png").Length
            $writer.Write([byte[]]($edge,$edge,0,0,1,0,32,0))
            $writer.Write([uint32]$length)
            $writer.Write([uint32]$offset)
            $offset += $length
        }
        foreach ($s in $sizes) { $writer.Write([IO.File]::ReadAllBytes("$root\extension\icons\$s.png")) }
    } finally { $writer.Dispose() }
}

# 持有 ZIP 的只读句柄直至编译结束，保证写入向导的资源和刚校验的内容相同。
$payload = (Resolve-Path -LiteralPath $Zip).ProviderPath
$file = [IO.File]::OpenRead($payload)
try {
    $hash = (Get-FileHash -InputStream $file -Algorithm SHA256).Hash.ToLowerInvariant()
    $file.Position = 0
    $archive = [IO.Compression.ZipArchive]::new($file, [IO.Compression.ZipArchiveMode]::Read, $true)
    try { $size = Test-YQPayload $archive } finally { $archive.Dispose() }
    $work = Join-Path $root ('.build\setup-' + [guid]::NewGuid().ToString('N'))
    [void][IO.Directory]::CreateDirectory($work)
    Write-YQIcon "$work\YQ.ico"
    @"
using System.Reflection;
[assembly: AssemblyTitle("YQ视频下载器安装向导")]
[assembly: AssemblyProduct("YQ视频下载器")]
[assembly: AssemblyVersion("$version.0")]
[assembly: AssemblyFileVersion("$version.0")]
[assembly: AssemblyInformationalVersion("$version")]
namespace YQSetup {
    internal static class Metadata {
        internal const string Version = "$version";
        internal const string ArchiveHash = "$hash";
        internal const long Size = ${size}L;
    }
}
"@ | Set-Content -LiteralPath "$work\Metadata.cs" -Encoding utf8

    # 资源参数用逗号分隔。遇到带分隔符的路径时，给 ZIP 使用临时的简单文件名。
    if ($payload -match '[,;]') {
        [IO.File]::Copy($payload, "$work\payload.zip", $false)
        $payload = 'payload.zip'
    }
    $refs = 'WPF\PresentationCore','WPF\PresentationFramework','WPF\WindowsBase','System.Xaml',
        'System.IO.Compression','System.Web.Extensions' | ForEach-Object { "/reference:$framework\$_.dll" }
    $flags = @('/nologo','/target:winexe','/platform:x64','/optimize+','/codepage:65001',
        '/win32manifest:..\..\installer\app.manifest','/win32icon:YQ.ico','/out:YQSetup.exe',
        "/resource:$payload,payload.zip",'/resource:..\..\installer\Wizard.xaml,Wizard.xaml',
        '/resource:..\..\extension\icons\128.png,logo.png')
    Push-Location -LiteralPath $work
    try {
        & $compiler @flags @refs Metadata.cs ..\..\installer\Install.cs ..\..\installer\Wizard.cs ..\..\installer\FolderPicker.cs
        if ($LASTEXITCODE) { throw '安装向导编译失败。' }
    } finally { Pop-Location }
} finally { $file.Dispose() }

# 即使构建期间出现同名文件，也不能覆盖。
[void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($target))
[IO.File]::Move("$work\YQSetup.exe", $target)
Get-Item -LiteralPath $target | Select-Object FullName,Length
(Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash.ToLowerInvariant()

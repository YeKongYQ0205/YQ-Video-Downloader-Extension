# 每次只生成一份完整安装包。可用 -SourceZip 同时交付经独立重建验证的源码快照。
param(
    [Parameter(Mandatory)][string]$Directory,
    [Parameter(Mandatory)][string]$Zip,
    [string]$SourceZip,
    [string]$Go='go'
)
$ErrorActionPreference = 'Stop'
$dir = (Resolve-Path -LiteralPath $Directory).ProviderPath
$Zip = [IO.Path]::GetFullPath($Zip, $PWD.ProviderPath)
if(Test-Path -LiteralPath $Zip){throw 'Destination ZIP already exists'}
if ($SourceZip) {
    $SourceZip = [IO.Path]::GetFullPath($SourceZip, $PWD.ProviderPath)
    if ($SourceZip -eq $Zip -or (Test-Path -LiteralPath $SourceZip)) {throw 'Source ZIP already exists or matches the installer path'}
}
$manifest = Get-Content -LiteralPath "$dir\extension\manifest.json" -Encoding utf8 -Raw | ConvertFrom-Json
# 明确列出可以分发的文件，避免测试记录、调试页面或用户配置混入压缩包。
$files = @('0-使用说明.txt','1-安装.cmd','2-卸载.cmd')
$files += 'manifest.json','popup.html','popup.css','popup.js','controls.js','catalog.js','plan.js','sidepanel.html','worker.js','douyin.js','douyin-worker.js','bili.js','bili-rules.json' | ForEach-Object {"extension/$_"}
$files += 'icons/16.png','icons/24.png','icons/32.png','icons/48.png','icons/64.png','icons/128.png','icons/256.png',
    'icons/yq-crimson-a1-small.svg','icons/yq-crimson-a1.svg' | ForEach-Object {"extension/$_"}
$shared = @($files)
$files += 'VideoBatch.exe','yt-dlp.exe','ffmpeg.exe','ffprobe.exe' | ForEach-Object {"native/$_"}
$files += 'THIRD-PARTY.txt','LGPL-3.0.txt','GPL-3.0.txt','yt-dlp-LICENSE.txt','Go-LICENSE.txt','x-sys-LICENSE.txt' | ForEach-Object {"licenses/$_"}
# 允许目录中存在旧校验表和安装生成的本地主机清单。校验表会重新生成，含本机路径的清单不入包。
$allowed = $files + @('SHA256SUMS.txt','native/io.yq.video_batch.json')
# 先拒绝目录联接、符号链接和清单外文件，防止打包时沿文件系统链接读取目录外的内容。
foreach($item in (Get-ChildItem -LiteralPath $dir -Force -Recurse)){
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint){throw 'Unexpected filesystem link'}
    $relative = [IO.Path]::GetRelativePath($dir,$item.FullName).Replace('\','/')
    if (!$item.PSIsContainer -and $relative -cnotin $allowed){throw "Unexpected file $relative"}
}
# 检查版本与文件内容。扩展和入口脚本要与源码一致，本地程序要与本次构建产物一致。
if ((Get-Item -LiteralPath "$dir\native\VideoBatch.exe").VersionInfo.ProductVersion -ne $manifest.version){throw 'Version mismatch'}
if (!(Get-Content -LiteralPath "$dir\licenses\THIRD-PARTY.txt" -First 1 -Encoding utf8).Contains(" $($manifest.version) ")) {throw 'Third-party notice version mismatch'}
$setup = Get-Content -LiteralPath "$PSScriptRoot\source\setup_windows.go" -Raw -Encoding utf8
$checks = foreach ($file in $files) {
    $hash = (Get-FileHash -LiteralPath (Join-Path $dir $file) -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($file -like 'extension/*' -or $file -notmatch '/') {
        if ((Get-FileHash -LiteralPath (Join-Path $PSScriptRoot $file)).Hash -ne $hash){throw "Wrong release file $file"}
    } elseif($file -eq 'native/VideoBatch.exe'){
        if ((Get-FileHash -LiteralPath "$PSScriptRoot\.build\VideoBatch.exe").Hash -ne $hash){throw 'Host differs from build output'}
    } elseif($file -like 'native/*.exe'){
        $tool = [regex]::Escape([IO.Path]::GetFileName($file))
        if ($setup -notmatch ('"' + $tool + '":\s*"' + $hash + '"')) {throw "Tool hash differs from installer check: $file"}
    }
    "$hash  $file"
}
# 源码包与安装包共用扩展和安装入口。只选择开发所需文件，不递归收集缓存、临时资源或本机设置。
if ($SourceZip) {
    $sourceFiles = $shared + @('.gitattributes','.gitignore','LICENSE','README.md','开发说明.md','功能说明.md','升级说明.txt','build.ps1','package.ps1',
        'brand/512.png','brand/1024.png','brand/yq-icon-crimson.ico',
        'docs/installer.png','docs/review.png','docs/space.png',
        'installer/app.manifest','installer/Install.cs','installer/Wizard.cs','installer/FolderPicker.cs','installer/Wizard.xaml',
        'installer/build.ps1','installer/test.ps1','installer/Tests.cs',
        'source/go.mod','source/go.sum','source/VideoBatch.manifest',
        'tests/caption.png','tests/douyin.test.cjs','tests/worker.test.cjs','tests/open-folder.ps1',
        'tests/picker.ps1','tests/popup.py','tests/benchmark.py','tests/pipeline.py','tests/extension_smoke.py','tests/native_release.py')
    # 源码快照随附本项目及第三方组件的许可证，沿用发行文件的显式清单。
    $sourceFiles += $files | Where-Object { $_ -like 'licenses/*' }
    $sourceFiles += Get-ChildItem -LiteralPath "$PSScriptRoot\source" -File -Filter '*.go' |
        Sort-Object Name | ForEach-Object { "source/$($_.Name)" }
    $snapshot = Join-Path "$PSScriptRoot\.build" ('release-' + [guid]::NewGuid().ToString('N'))
    foreach ($path in $sourceFiles) {
        $item = Get-Item -Force -LiteralPath (Join-Path $PSScriptRoot $path)
        for ($parent=$item.Directory; $parent -and $parent.FullName -ne $PSScriptRoot; $parent=$parent.Parent) {
            if ($parent.Attributes -band [IO.FileAttributes]::ReparsePoint) {throw "Unexpected source link: $path"}
        }
        if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) {throw "Unexpected source link: $path"}
        $copy = Join-Path $snapshot $path
        [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($copy))
        [IO.File]::Copy($item.FullName,$copy,$false)
        if ($path -in $shared -and (Get-FileHash -LiteralPath $copy).Hash -ne (Get-FileHash -LiteralPath (Join-Path $dir $path)).Hash) {
            throw "Source snapshot mismatch: $path"
        }
    }
    # 只从快照重新生成 Windows 资源与 EXE，避免相同版本号对应不同实现。
    & "$snapshot\build.ps1" -Go $Go | Out-Host
    if ((Get-FileHash -LiteralPath "$snapshot\.build\VideoBatch.exe").Hash -ne (Get-FileHash -LiteralPath "$dir\native\VideoBatch.exe").Hash) {
        throw 'Rebuilt source snapshot does not match the release executable'
    }
}
# 校验表使用无 BOM 的 UTF-8，逐行写入文件摘要和包内相对路径，不对校验表自身计算摘要。
$utf8 = [Text.UTF8Encoding]::new($false)
[IO.File]::WriteAllLines("$dir\SHA256SUMS.txt",[string[]]$checks,$utf8)
# 用排他创建方式打开目标，防止前置检查之后有同名文件被覆盖。
function Write-YQArchive([string]$Destination,[string]$Base,[string[]]$Entries,[string]$Prefix='') {
    $stream=[IO.File]::Open($Destination,[IO.FileMode]::CreateNew,[IO.FileAccess]::ReadWrite,[IO.FileShare]::None)
    try {
        $pack=[IO.Compression.ZipArchive]::new($stream,[IO.Compression.ZipArchiveMode]::Create,$true,$utf8)
        try {
            foreach ($path in $Entries) {
                [void][IO.Compression.ZipFileExtensions]::CreateEntryFromFile($pack,(Join-Path $Base $path),($Prefix+$path),[IO.Compression.CompressionLevel]::Optimal)
            }
        } finally { $pack.Dispose() }
    } finally { $stream.Dispose() }
    Get-Item -LiteralPath $Destination | Format-List FullName,Length
    (Get-FileHash -LiteralPath $Destination -Algorithm SHA256).Hash
}
Write-YQArchive $Zip $dir ($files + 'SHA256SUMS.txt')
if ($SourceZip) { Write-YQArchive $SourceZip $snapshot $sourceFiles 'YQ视频下载器-浏览器扩展源码/' }

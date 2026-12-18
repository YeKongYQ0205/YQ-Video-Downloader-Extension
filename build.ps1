# 在 PowerShell 7 中运行。Go 可由 -Go 指定，资源编译使用 GNU windres，开启测试时还需 Node.js。
param([string]$Go='go', [switch]$Test, [string]$Native)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$root = $PSScriptRoot
# 中间文件和成品集中在 .build。Go 链接器使用的资源对象单独生成到 source 目录。
$out = Join-Path $root '.build'
[IO.Directory]::CreateDirectory($out) | Out-Null
# 固定构建 Windows x64 图形程序，使用本地工具链，避免构建时自动切换 Go 版本。
$env:CGO_ENABLED = '0'
$env:GOARCH = 'amd64'
$env:GOOS = 'windows'
$env:GOTOOLCHAIN = 'local'
# 从扩展清单取统一版本号，写入 EXE 的产品版本和文件版本，打包阶段还会检查两者是否一致。
$spec = Get-Content -LiteralPath "$root\extension\manifest.json" -Raw -Encoding utf8 | ConvertFrom-Json
$version = [Version]$spec.version
if ($spec.version_name -cne "v$version" -or
    (Get-Content -LiteralPath "$root\source\identity_windows.go" -Raw -Encoding utf8) -cnotmatch
        ('(?m)^\s*appVersion\s*=\s*"' + [regex]::Escape($spec.version) + '"')) {
    throw '扩展、显示版本和本地组件版本必须一致。'
}
# 将扩展的七种原始 PNG 尺寸放入同一个 ICO，供资源管理器和不同缩放比例下的窗口选择。
$sizes = @(16,24,32,48,64,128,256)
$writer = [IO.BinaryWriter]::new([IO.File]::Create("$out\YQ.ico"))
try {
    $writer.Write([uint16]0)
    $writer.Write([uint16]1)
    $writer.Write([uint16]$sizes.Count)
    # ICO 头占 6 字节，每条目录记录占 16 字节。先计算各图像起始位置，再依次追加原始 PNG 数据。
    $offset = 6 + 16*$sizes.Count
    foreach ($s in $sizes) {
        $png = Get-Item -LiteralPath "$root\extension\icons\$s.png"
        # ICO 目录中宽高各占一字节，256 像素记为 0。
        $edge = if ($s -eq 256) { 0 } else { $s }
        $writer.Write([byte[]]($edge,$edge,0,0))
        $writer.Write([uint16]1)
        $writer.Write([uint16]32)
        $writer.Write([uint32]$png.Length)
        $writer.Write([uint32]$offset)
        $offset += $png.Length
    }
    foreach ($s in $sizes) { $writer.Write([IO.File]::ReadAllBytes("$root\extension\icons\$s.png")) }
} finally { $writer.Dispose() }
# Windows 资源版本字段使用四段整数。图标资源号 101 与目录选择框读取的编号一致。
$tuple = "$($version.Major),$($version.Minor),$($version.Build),0"
@"
101 ICON "YQ.ico"
#define RT_MANIFEST 24
1 RT_MANIFEST "../source/VideoBatch.manifest"
1 VERSIONINFO
FILEVERSION $tuple
PRODUCTVERSION $tuple
FILEOS 0x40004
FILETYPE 0x1
BEGIN
 BLOCK "StringFileInfo"
 BEGIN
  BLOCK "040904B0"
  BEGIN
   VALUE "FileDescription", "YQ VideoBatch Native Messaging Host\0"
   VALUE "FileVersion", "$version.0\0"
   VALUE "ProductName", "YQ VideoBatch\0"
   VALUE "ProductVersion", "$version\0"
   VALUE "OriginalFilename", "VideoBatch.exe\0"
  END
 END
 BLOCK "VarFileInfo"
 BEGIN
  VALUE "Translation", 0x409, 1200
 END
END
"@ | Set-Content -LiteralPath "$out\host.rc" -Encoding ascii
# 在资源文件所在目录执行 windres，确保清单与图标的相对路径能正确解析。
Push-Location -LiteralPath $out
try {
    & windres -F pe-x86-64 -i host.rc -O coff -o ../source/yq_windows_amd64.syso
    if ($LASTEXITCODE) {throw 'Windows resource compilation failed'}
} finally { Pop-Location }
Push-Location -LiteralPath "$root\source"
try {
    # 先验证模块缓存。开启测试后再执行 Go 单测、静态检查、扩展后台测试和各脚本语法检查。
    & $Go mod verify
    if ($LASTEXITCODE) {throw 'Failed to verify Go modules'}
    if ($Test) {
        # 指向随包下载工具所在目录，让需要实际工具的集成测试也能运行。
        if ($Native) { $env:VB_BIN = (Resolve-Path -LiteralPath $Native).ProviderPath }
        & $Go test -count=1 -timeout 180s ./...
        if ($LASTEXITCODE) {throw 'Go tests failed'}
        & $Go vet ./...
        if ($LASTEXITCODE) {throw 'Go vet failed'}
        $scripts = @(Get-ChildItem -LiteralPath "$root\tests" -Filter '*.test.cjs' -File | ForEach-Object FullName)
        & node --test @scripts
        if ($LASTEXITCODE) {throw 'Extension tests failed'}
        foreach ($js in Get-ChildItem -LiteralPath "$root\extension" -Filter '*.js' -File) {
            & node --check $js.FullName
            if ($LASTEXITCODE) {throw 'Extension syntax error'}
        }
    }
    # 发布版使用图形子系统，浏览器调用时不弹控制台。安装模式会在程序内另行连接调用方的控制台。
    & $Go build -trimpath -buildvcs=false -ldflags '-s -w -H=windowsgui' -o "$out\VideoBatch.exe" .
    if ($LASTEXITCODE) {throw 'Native host build failed'}
} finally { Pop-Location }
Get-Item -LiteralPath "$out\VideoBatch.exe" | Select-Object FullName,Length

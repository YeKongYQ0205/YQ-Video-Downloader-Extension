#requires -Version 7.0
# 使用交付 EXE 的副本和专用目录测试。只在测试目录模拟注册，保留截图和解包结果供复核。
param([Parameter(Mandatory)][string]$Exe, [string]$PreviousDirectory)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$root = Split-Path -Parent $PSScriptRoot
$scratch = Join-Path $root ('.build\wizard-check-' + [guid]::NewGuid().ToString('N').Substring(0, 10))
[void][IO.Directory]::CreateDirectory($scratch)
$inputFile = (Resolve-Path -LiteralPath $Exe).ProviderPath
[IO.File]::Copy($inputFile, "$scratch\YQSetup.exe", $false)
if ((Get-FileHash -LiteralPath $inputFile).Hash -ne (Get-FileHash -LiteralPath "$scratch\YQSetup.exe").Hash) {
    throw '测试副本与输入文件不符。'
}
$fx = Join-Path $env:WINDIR 'Microsoft.NET\Framework64\v4.0.30319'
$refs = 'WPF\PresentationCore','WPF\PresentationFramework','WPF\WindowsBase','System.Xaml' |
    ForEach-Object { "/reference:$fx\$_.dll" }
$testArgs = @()
if ($PreviousDirectory) { $testArgs += (Resolve-Path -LiteralPath $PreviousDirectory).ProviderPath }
Push-Location -LiteralPath $scratch
try {
    & "$fx\csc.exe" /nologo /codepage:65001 /platform:x64 /target:exe /out:Tests.exe /reference:YQSetup.exe @refs "$PSScriptRoot\Tests.cs"
    if ($LASTEXITCODE) { throw '测试程序编译失败。' }
    & .\Tests.exe @testArgs
    if ($LASTEXITCODE) { throw "安装向导测试失败。测试目录为 $scratch" }
    Write-Output $scratch
} finally { Pop-Location }

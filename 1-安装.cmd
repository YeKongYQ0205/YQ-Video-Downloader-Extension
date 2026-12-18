@echo off
setlocal EnableExtensions DisableDelayedExpansion
chcp 65001 >nul
rem 批处理文件以自身所在目录为基准查找本地组件，路径中有空格或感叹号时也可用。
title YQ VideoBatch - install
if not exist "%~dp0native\VideoBatch.exe" (
  echo Missing VideoBatch.exe. Please extract the entire ZIP to a writable folder first.
  pause
  exit /b 1
)
rem 组件负责核对文件并注册当前用户的浏览器通信主机。失败时保留窗口供查看提示。
"%~dp0native\VideoBatch.exe" --install 2>&1
if errorlevel 1 (
  echo.
  echo install failed. Please check the message above.
  pause
  exit /b 1
)
echo.
pause
exit /b 0

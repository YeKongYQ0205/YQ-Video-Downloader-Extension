@echo off
setlocal EnableExtensions DisableDelayedExpansion
chcp 65001 >nul
rem 通过本目录的组件卸载，以便核对注册记录属于哪个安装位置。
title YQ VideoBatch - uninstall
if not exist "%~dp0native\VideoBatch.exe" (
  echo Missing VideoBatch.exe. Please extract the entire ZIP to a writable folder first.
  pause
  exit /b 1
)
rem 由本地组件显示清理范围并读取确认。已保存的视频保留在原文件夹。
"%~dp0native\VideoBatch.exe" --uninstall 2>&1
if errorlevel 1 (
  echo.
  echo uninstall failed. Please check the message above.
  pause
  exit /b 1
)
echo.
pause
exit /b 0

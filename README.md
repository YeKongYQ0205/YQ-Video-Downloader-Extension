<img align="right" src="extension/icons/128.png" alt="YQ" width="80" height="80">

# YQ 视频下载器 · 浏览器扩展

在 Chrome 或 Edge 的弹窗和侧边栏中选择视频、画质和文件名，由 Windows 本地组件下载、合并和校验文件。支持批量处理、暂停续传、重复提醒和下载前空间检查。

**[下载 v1.0.0 安装向导](https://github.com/YeKongYQ0205/YQ-Video-Downloader-Extension/releases/download/v1.0.0/YQ-Video-Downloader-Extension-v1.0.0-Win11-x64.exe)**　·　[手动安装 ZIP](https://github.com/YeKongYQ0205/YQ-Video-Downloader-Extension/releases/download/v1.0.0/YQ-Video-Downloader-Extension-v1.0.0-Win11-x64.zip)　·　[全部文件与测试报告](https://github.com/YeKongYQ0205/YQ-Video-Downloader-Extension/releases/tag/v1.0.0)

适用环境为 **Windows 11 x64、Chrome 或 Microsoft Edge**。安装盘请预留 320 MB。即使改了视频保存位置，断点续传仍需要可写的 D 盘。

## 安装与首次使用

1. 运行 **EXE 安装向导**，点击「开始安装」。使用完整 ZIP 时，请先全部解压到长期保留的目录，再运行 `1-安装.cmd`。两种方式任选其一。
2. 按向导提示复制扩展路径，打开 `chrome://extensions` 或 `edge://extensions`，开启开发者模式。点击「加载已解压的扩展」，选择安装目录下的 `extension` 文件夹。
3. 点击浏览器工具栏里的 YQ，确认显示「已连接」。点「使用当前页」或粘贴链接，开始检索，勾选需要的视频后点击「下载选中项」。

每个浏览器个人资料只需添加一次。更新前请暂停或完成下载，关闭弹窗和侧边栏。更新后，在各个人资料的扩展管理页重新加载 YQ。连接异常时先点「重新连接」，仍有问题可用同版本向导「检查并修复」。

> GitHub 的 **Code → Download ZIP** 是源码快照。安装需要配套的本地组件和下载工具，请使用上面的 EXE 或完整 ZIP。v1.0.0 的 EXE 尚未进行数字签名，可用 [SHA-256 清单](https://github.com/YeKongYQ0205/YQ-Video-Downloader-Extension/releases/download/v1.0.0/SHA256SUMS.txt) 核对文件。

```powershell
Get-FileHash -Algorithm SHA256 -LiteralPath '.\YQ-Video-Downloader-Extension-v1.0.0-Win11-x64.exe'
```

## 使用场景

| 勾选视频与切换画质 | 查看磁盘空间与文件名 |
| --- | --- |
| ![检索结果中勾选两集并选择 MP4 1080p](docs/review.png) | ![下载前检查成品目录、临时目录和命名示例](docs/space.png) |

两张截图均来自离线测试，使用演示数据。

| 需要做什么 | 在 YQ 中操作 |
| --- | --- |
| 批量保存 | 粘贴多条链接或分享文字，检索后勾选目标。支持常规视频、播放列表、bilibili 分 P 与番剧、抖音单条视频等。 |
| 只解析选中的视频 | 点击「解析选中」，逐项选择画质。下载前可查看预计空间和文件名。 |
| 整理文件 | 在设置中自定义命名模板，例如 `{剧名} - 第{集号}集 [{画质} {编码}]`。默认保存到 `D:\YQ_Downloads`。 |
| 继续未完成的任务 | 回到原浏览器个人资料的普通窗口打开 YQ。不同浏览器和个人资料分别管理任务。 |

## 权限与数据

扩展通过浏览器的原生消息接口与本机程序通信。使用 bilibili 播放信息、抖音网页读取或下载通知时，按需授予相应的可选权限。常规窗口的任务、续传数据和下载记录保存在本机，卸载前请先完成需要保留的任务。

请仅下载有权保存的内容。视频是否可用取决于站点、账号权限和实际播放源，试看、无权访问及 DRM 保护的内容不作为正片下载。反馈问题时请隐去账号信息、签名链接和本机路径。

[详细使用说明](0-使用说明.txt)　·　[功能与限制](功能说明.md)　·　[更新与修复](升级说明.txt)

## 从源码构建

| 目录 | 内容 |
| --- | --- |
| [extension](extension/) | Manifest V3 扩展、弹窗、侧边栏、后台脚本及图标 |
| [source](source/) | Go 编写的 Windows 本地组件和单元测试 |
| [installer](installer/) | C# / WPF 安装向导及隔离测试 |
| [tests](tests/) | Node.js、浏览器界面和本机通信测试 |

在仓库根目录打开 PowerShell 7。仅运行扩展单元测试时只需 Node.js。

```powershell
node --test tests/douyin.test.cjs tests/worker.test.cjs
```

完整构建还需要 Go 和 GNU windres。准备对应版本的下载工具后，按 [开发说明](开发说明.md) 构建本地组件、运行集成测试或重建安装向导。构建和打包时会分别核对扩展版本、工具摘要和发行文件。

## 许可证

本项目的自有代码、文档与图标按 [MIT 许可证](LICENSE) 开放。yt-dlp、FFmpeg、FFprobe、Go 及其相关依赖各自保留原许可证。具体版本、源码地址和文件摘要见 [第三方组件说明](licenses/THIRD-PARTY.txt)。

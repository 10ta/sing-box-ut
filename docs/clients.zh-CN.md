# Android、Windows 与 macOS 客户端

[English](clients.md) · **简体中文**

## Android

Android 应用沿用官方的 application id，所以不能和官方 SFA 同时安装，两者之间切换要先卸载。文件名以 `_throwaway-key` 结尾的 APK 是用一次性密钥签的，不能覆盖升级。

应用里的检查更新（**设置 → 应用 → 检查更新**，以及通过 Shizuku 或 root 静默安装的**自动更新**）查的是本仓库的 release，不是官方的，不管更新通道选的是哪个；更新来源保持 GitHub（F-Droid 给的是官方 APK，装不上）。它读 `sing-box_android_arm64.json`（版本号码 = 上游的 × 100 + `-ut.N` 的 N），所以每个 `-ut` 构建都算更新。若已装版本仍指向官方发布源，需手动更新一次。

**静默安装**关闭时（默认），点**更新**会下载 APK，然后打开 Android 自己的安装界面，点**更新**确认即可（第一次 Android 会要求允许 SFA 安装应用）。VPN 一直运行，直到 Android 开始安装（那时系统会停掉应用；更新完再打开）。打开安装界面之前，应用会检查下载的 APK：下载不完整，或者之前缓存的 APK 不比已装版本新，就删掉并提示，再点**更新**会重新下载；没有「安装未知应用」权限时会打开这个设置。每一步都以 `UTUpdate` 为标签记日志（`adb logcat -s UTUpdate`）。更新说明不再显示代码格式。打开**静默安装**后，Root 和 Shizuku 仍是上游的静默安装，安装前会先停掉 VPN（LSPosed 模块激活时一律用 Root）；后台的**自动更新**只有用这两种方式时才会安装，否则下次打开应用时提示更新。安装失败时，更新对话框里的**查看发布**会打开 release 页面，可以在那里下载 APK 手动安装。

## Windows（SFW）

Windows 客户端用自签名证书签名，首次运行 SmartScreen 会拦（点**更多信息 → 仍要运行**）。安装后替换已装的官方 SFW；旧的 Electron 版 SFW先卸载。检查更新（**设置 → 应用 → 检查更新**）查的是本仓库的 release，不管选的是哪个通道，`-ut.N` 更大就算新版本。更新时提示**签名不符**，说明安装包和已装服务的签名者不同；仓库配了固定的[签名证书](maintenance.zh-CN.md#secrets)，各个 release 的签名者才一致。如果已装的客户端查的是官方 release，先手动安装一次新的 `SFW_windows_<架构>.exe`。原生客户端用自己的界面，不是网页面板：面板上的新增功能（质量徽标、右键测速、测试 URL、背景图）只在浏览器里有；内核的功能（`ut_quality`、`ut_balance`、`ut_reroute`、XHTTP、WARP）在 SFW 里照样生效。Windows 自带的 emoji 字体没有国旗，会显示成两个字母（US、KR）；客户端为此带了 [Twemoji](https://github.com/10ta/twemoji-color-font)（在 `windows/`），分组、连接、日志、提示气泡和托盘菜单里的 emoji 都用它画；文字和别处的 emoji 仍用系统字体。Twemoji 出新版时由[每日更新](maintenance.zh-CN.md#更新是怎么发生的)跟进。双击托盘图标直接打开窗口并显示在最前；左键单击要等最多 0.3 秒，确认不是双击才弹出托盘菜单，右键则立刻弹出。某个 release 没编出安装包时，等 Windows 客户端跟上，每日更新会补上。

## macOS

上游的 macOS 客户端（SFM）要求 macOS 13，也没有这些补丁。macOS 包是一个文件夹 `sing-box-ut/`，把打过补丁的内核作为 launchd 服务运行：

1. 解压到哪里都可以（以后移动了的话，再运行一次安装）。macOS 不允许后台服务读取「下载」「桌面」「文稿」、iCloud 云盘和外接磁盘，所以在这些位置运行安装时，它会先把文件夹移到个人文件夹（`~/sing-box-ut`），再接着安装。
2. 右键 `安装.command` → **打开**（只有第一次需要，因为脚本没有签名），输入本机登录密码。
3. 粘贴配置的订阅地址（完整的 sing-box JSON，和 SFA 的远程配置一样）；或者直接回车，把 `config.json` 放进文件夹后再运行一次安装。

服务以 root 运行（TUN 需要），开机自启，退出后自动拉起。每小时按 `settings.conf` 看哪些更新到期了：`CONFIG_URL` 的配置（默认每 12 小时：`sing-box check` 通过、内容有变化才替换，然后重新加载），以及本仓库的新 release（每 24 小时：先用新本体检查当前配置再安装，服务起不来就回滚）。`管理.command` 查看状态、启动、停止、立即更新、看日志、打开面板；`卸载.command` 删除服务。macOS 上的 sing-box 不会修改系统 DNS（SFM 会），发往路由器的查询（路由器地址通常被排除在 TUN 之外）会绕过它，拿到被污染的结果：所以配置里有 TUN 时，服务会把所有网络的 DNS 设为 `settings.conf` 里的 `SYSTEM_DNS`（`223.5.5.5 119.29.29.29`，TUN 会截获这些公网地址的查询，服务停止时也能直接用；留空则不改），卸载时恢复原来的设置。所有文件（包括日志、备份和下载）都在这个文件夹里，只有两个 launchd plist 放在 `/Library/LaunchDaemons`。

本体支持 macOS 12 及以上。naive 出站要加载文件夹里的 `libcronet.dylib`，它需要 macOS 13（当前的 Chromium）：在 macOS 12 上，带 naive 出站的配置用不了。USB/IP 服务（`with_usbip`）没有编进去，和上游给旧版 macOS 的构建一样：它需要 macOS 15 的 API。服务以 root 身份运行用户自己的文件夹里的程序，所以能改动这个文件夹的程序就能以 root 执行代码。

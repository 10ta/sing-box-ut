# Android, Windows and macOS clients

**English** · [简体中文](clients.zh-CN.md)

## Android

The Android app keeps the official application id, so it cannot be installed next to the official SFA, and switching between the two needs an uninstall first. An APK whose name ends in `_throwaway-key` was signed with a one-off key and cannot be updated in place.

The app's update check (**Settings → App → Check for updates**, and **Auto update** for a silent install through Shizuku or root) asks this repository's releases, not the official ones, whatever the track setting says; keep the update source on GitHub (F-Droid offers the official APK, which does not install over this one). It reads `sing-box_android_arm64.json` (the version code: upstream's × 100 + N of `-ut.N`), so every `-ut` build counts as newer. If the installed app checks official releases, update it manually once.

With the default install method (system package installer), **Update** downloads the APK and opens Android's own install screen for it: confirm with **Update** (the first time, Android asks to allow SFA to install apps). The VPN keeps running until Android starts the install (it then stops the app; start it again after the update). Before the install screen opens, the app checks the downloaded APK: a broken download, or one cached earlier that is not newer than the installed version, is deleted with a message, and the next **Update** downloads again; without the "install unknown apps" permission it opens that setting. Each step is logged under the tag `UTUpdate` (`adb logcat -s UTUpdate`). Release notes are shown without code formatting. Root and Shizuku keep upstream's silent install, which stops the VPN first; background **Auto update** installs only with one of those, otherwise the update is offered at the next launch. If installing fails, **View release** in the update dialog opens the release page, where the APK can be downloaded and installed by hand.

## Windows (SFW)

The Windows client is signed with a self-signed certificate, so SmartScreen warns on first run (**More info → Run anyway**). It replaces an installed official SFW; uninstall the old Electron SFW first. Its update check (**Settings → App → Check for updates**) asks this repository's releases, whatever the track says, and counts a higher `-ut.N` as newer. If the installed client checks official releases, install the new `SFW_windows_<arch>.exe` by hand once. The native client has its own interface, not the web dashboard: the dashboard's additions (quality badges, right-click tests, test URL, background) are in the browser only, while the core's (`ut_quality`, `ut_balance`, `ut_reroute`, XHTTP, WARP) work in SFW too. A release without the installer gets it from the daily update once the Windows client has caught up.

## macOS

Upstream's macOS client (SFM) needs macOS 13 and lacks these patches. The macOS archive is a folder, `sing-box-ut/`, that runs the patched core as a launchd service:

1. Unpack it anywhere (moved later: run the installer again). macOS does not let a background service read Downloads, Desktop, Documents, iCloud Drive or external disks, so an installer started there first moves the folder to your home folder (`~/sing-box-ut`) and goes on from there.
2. Right-click `安装.command` (Install) → **Open** (the first time only: the scripts are unsigned), enter your login password.
3. Paste the URL of your config (a complete sing-box JSON, like SFA's remote profiles), or press Enter and put `config.json` into the folder, then run the installer again.

The service runs as root (TUN needs it), starts at boot and restarts when it exits. Every hour it checks what `settings.conf` says is due: the config from `CONFIG_URL` (every 12 h by default: `sing-box check`, replaced only if it changed, then reloaded), and a newer release of this repository (every 24 h: checked with the current config by the new binary before it is installed, rolled back if the service does not come up). `管理.command` (Manage) shows the state, starts, stops, updates now, shows the logs and opens the dashboard; `卸载.command` (Uninstall) removes the service. sing-box on macOS does not change the system's DNS servers (SFM does), so queries to a router (often excluded from the TUN) would skip it and get polluted answers: while the config has a TUN inbound, the service sets every network service's DNS to `SYSTEM_DNS` in `settings.conf` (`223.5.5.5 119.29.29.29`, public addresses the TUN captures, still usable directly when it is stopped; empty: left alone) and the uninstaller puts the old settings back. Everything, logs, backups and downloads included, stays in the folder; only the two launchd plists go to `/Library/LaunchDaemons`.

The binary runs on macOS 12 and later. The naive outbound loads `libcronet.dylib` from the folder, which needs macOS 13 (current Chromium): on macOS 12 a config with a naive outbound does not work. The USB/IP service (`with_usbip`) is left out, as in upstream's own build for older macOS: it needs macOS 15 APIs. Since the service runs as root from a folder you own, whatever can change that folder can run code as root.

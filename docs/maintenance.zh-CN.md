# 更新与维护

[English](maintenance.md) · **简体中文**

## 更新是怎么发生的

两个文件钉住每个提交构建的内容：`upstream.ref`（一个 sing-box tag）和 `lx.ref`（一个 sing-box-lx 提交）。`update` workflow 每天：

1. 在 `main` 之上试更新的 sing-box tag。
2. 试更新的 sing-box-lx 提交。如果本项目复制的文件都没变，只提交新的 `lx.ref`，不构建。
3. 最新的 release 缺 APK、Windows 客户端或 macOS 包时，补编缺的那个。发布构建不含 macOS：发布后马上单独运行这一步，把 macOS 包附上。没编成的客户端也这样重试。
4. 当天没有新版本要构建时，给 Windows 客户端换上更新的 [Twemoji](https://github.com/10ta/twemoji-color-font) 字体（`windows/twemoji.ref`）。字体检查通过后直接提交到 `main`，不构建，随下一个 release 发出。

GitHub 经常没有空闲的 macOS 机器，所以每个 macOS 包都在单独的一次运行（`macos.yml`）里编，等不到机器就撤回，由 `update` workflow 每三小时再试。

试验的变化只有在单元测试、Linux 和 Windows 构建、Xray 互通测试全部通过后，才会成为 `main` 上的提交并发布。失败的不会动 `main` 和已发布的版本，会发一条 Telegram 消息，并开一个标签为 `auto-update` 的 issue，写明试了什么、哪些 job 失败、相关的日志行。sing-box 的更新失败不会挡住 sing-box-lx 的更新，反之亦然。

发布不等 APK：它的构建时间约是其余部分的两倍，所以同时开编，编好后自动附到已发布的 release，并另发一条 Telegram 消息，通常晚几分钟。在那之前 `releases/latest/download/sing-box_android_arm64.apk` 返回 404；应用里的检查更新仍以带 APK 的最新 release 为准，不受影响。

| Release | 对应的构建 |
|---|---|
| `<tag>-ut` | 一个 sing-box tag 的第一次构建 |
| `<tag>-ut.2`、`.3`、… | 同一个 tag 的后续构建：sing-box-lx 更新，或本仓库的改动 |

每个都发布为正式 release 并标为 latest。某个版本有问题时，把 latest 指回上一版：`gh release edit <tag> --latest`（`releases/latest/download/` 随即给出那一版的文件；Android 和 macOS 客户端取的是带有对应文件的最新 release，要让它们也看不到坏版本，把它改成草稿）。

## 旧 release

`prune-releases` 每周一运行：保留最新两个 sing-box 版本的 release（alpha、beta、正式版同样算），更早的删除，并列在这次运行的摘要里。手动运行 **Actions → prune-releases → Run workflow** 只列出，勾选 `delete` 才立即删除。删掉的文件无法恢复；git 标签保留。其他名字的 release 和草稿不动。`main` 的构建或更新正在运行，或者标为 latest 的 release 属于更早的版本时，一个都不删。

上一个版本留着，是为了新版本第一次构建有问题时能退回；客户端也需要它：更新检查会跳过缺少对应文件的 release。

## 绿和红

每个 workflow 只有两种结果。绿：不用管。红：有东西要修。Telegram 消息相应地以 ✅ 或 ❌ 开头，构建的最后一个 job `Result` 写明哪里不对。

| 红 | 写在哪里 |
|---|---|
| 核心检查、晋升到 main 或发布失败，没有新 release | issue `自动更新失败：…` 或 `构建失败：…` |
| 已经发布，但缺某个客户端的文件或面板 | issue `发布缺文件`，最新的 release 有了这些文件就自动关闭 |
| 失败过的更新还在等修复：修好之前每日运行一直是红的 | 那个更新的 issue |
| 因为没有空闲机器，连续 3 天的 release 都缺某个 macOS 包 | issue `发布缺文件` |
| 测试运行等不到 macOS 机器，没测成 | 运行本身：合并前重跑一次 |

下面这些是绿的，最多带一条提示：macOS 包在等机器；补丁靠三方合并打上；更新通过了测试，但期间 `main` 有新提交所以没有提交（下次重做）；没有配置可选的 Windows 证书。

网络失败时会重试下载（`scripts/retry.sh`），测试不重试：时好时坏的测试就是坏的，要修。

## 更新失败时

把 issue 链接交给修复的人。修复推到 `main`、它自己的构建通过之后，会马上重试同一个变化（否则下一次每日更新也会重试）；关闭 issue 也会让它重试。issue 在这个变化通过时自动关闭，而不是在修复本身的构建通过时：那次构建用的还是当前钉住的版本。想手动重试，运行 **Actions → update → Run workflow**。

issue 开头写明问题类型（补丁冲突、编译、链接、单元测试、互通、示例、Android、网络）以及每类该从哪里查起。补丁只是上下文移动了的话，会对照 `patches/BASE` 里的版本用三方合并打上，不会让更新失败；这次运行会带一条提示，写明是哪个补丁。

workflow 会自己往 `main` 提交，所以推送自己的改动前先拉取：

```bash
git pull --rebase
```

## 快速测试

推送到 `main` 和 `dashboard-pages` 以外的分支时，跑的是 `test` 工作流，而不是发布构建：vet、单元测试、linux/amd64、linux/arm64 和 windows/amd64 三个二进制、Xray 互通测试和客户端示例。Android、SFW、macOS 和面板只在它们自己的输入相对 `main` 有改动时才构建（换了 sing-box tag，或改了 `patches/deps/`、`scripts/prepare.sh`、`scripts/patch-deps.py` 时全部构建）。不发布，也不开 issue；合并进 `main` 且命中 `build.yml` 的路径过滤器才触发发布。

```bash
git switch -c test/my-change
git push -u origin test/my-change
```

**Actions → test → Run workflow** 可以对任意分支做同样的事，还能试别的 sing-box tag 或 sing-box-lx 提交（`upstream_ref`、`lx_ref`），或指定可选作业（`parts`：`auto`、`none`，或 `android sfw macos dashboard` 中的任意几个）。

## 给 Go 依赖打补丁

属于 Go 依赖（例如 quic-go）的修复放在 `patches/deps/<模块路径>/NNNN-<主题>.patch`，路径相对模块根目录。`prepare.sh` 会运行 `scripts/patch-deps.py`：从模块代理下载 `go.mod` 要求的版本，对照 `go.sum` 校验，解压到 `work/third_party/<模块路径>`，打上补丁，再往 `go.mod` 加一条 `replace`。`.ut-refs` 的 `DEPS_PATCHED` 列出打过补丁的模块。新增行标 `// ut:`，每个补丁只改它修的那几行。

依赖版本变动后补丁打不上时，构建会失败并输出 `patch-deps:` 开头的一行。新版本已经修好就删掉补丁（目录空了一并删掉），否则在新版本上重做。

## sing-box 换小版本

sing-box-lx 每个 sing-box 小版本一个分支（目前是 `lx-1.15`）。sing-box 进入下一个小版本后，更新会一直失败，直到把 `.github/workflows/update.yml` 里的 `LX_BRANCH` 改成 lx 的新分支。

## Xray 出新版本

互通测试钉死了 Xray 版本（`build.yml` 里的 `XRAY_VERSION`），因为服务端默认值会随版本变化。改掉版本号后推送，构建会告诉你测试是否还能通过。

## Secrets

| Secret | 必填 | 用途 |
|---|---|---|
| `ANDROID_KEYSTORE_BASE64` | ❌ | APK 签名用的 keystore 的 Base64。不设的话每次运行用一次性密钥；已有 release 用真密钥签过名时，缺了它构建会失败 |
| `ANDROID_KEYSTORE_PASS` | 配了 keystore 就必填 | keystore 密码 |
| `ANDROID_KEY_ALIAS`、`ANDROID_KEY_PASS` | ❌ | 密钥别名（默认取 keystore 里的第一个密钥）和密钥密码（默认同 keystore 密码） |
| `WINDOWS_SIGNING_P12_BASE64`、`WINDOWS_SIGNING_P12_PASS` | ❌ | Windows 客户端签名用的 PKCS#12 证书的 Base64 和密码。不设的话每次运行用一次性自签名证书，应用内每次更新都会提示**签名不符** |
| `TG_BOT_TOKEN`、`TG_CHAT_ID` | ❌ | 每次构建后发 Telegram 汇总，成功失败都发 |

`scripts/make-keystore.sh` 用 openssl 生成 keystore，并打印要保存的两个值。keystore 要留好：丢了的话，以后的 APK 无法覆盖升级已安装的版本。`scripts/make-windows-cert.sh` 同样生成 Windows 证书（自签名即可，客户端只要求应用和它的服务是同一个签名者）。

仓库 60 天没有活动时，GitHub 会停用定时 workflow，需要到 Actions 页面重新启用。

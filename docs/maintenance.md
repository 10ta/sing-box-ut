# Update & Maintenance

**English** · [简体中文](maintenance.zh-CN.md)

## How updates happen

Two files pin what each commit builds: `upstream.ref` (a sing-box tag) and `lx.ref` (a sing-box-lx commit). Every day the `update` workflow:

1. Tries a newer sing-box tag on top of `main`.
2. Tries a newer sing-box-lx commit. If none of the files this project copies changed, it only commits the new `lx.ref`, without a build.
3. Builds the APK, the Windows client and the macOS packages the newest release lacks. A release build leaves macOS out; this step runs right after it to attach those packages. A client whose build failed is retried the same way.
4. Unless it builds a new version, takes a newer [Twemoji](https://github.com/10ta/twemoji-color-font) font for the Windows client (`windows/twemoji.ref`). The font is checked and committed to `main` without a build; the next release carries it.

GitHub often has no macOS runner free. Each macOS package is therefore built in a run of its own (`macos.yml`), which is taken back when no runner turns up; the `update` workflow then tries again every three hours.

A tried change becomes a commit on `main` and a release only when the unit tests, the Linux and Windows builds and the Xray interop test pass. A failed one leaves `main` and the releases untouched, sends a Telegram message, and opens an issue labelled `auto-update` with what was tried, the failed jobs and their relevant log lines. A failed sing-box update does not hold back a sing-box-lx update, and the other way round.

A release does not wait for the APK, whose build takes about twice as long as everything else: it builds alongside and is attached to the published release a few minutes later, with a second Telegram message. Until then `releases/latest/download/sing-box_android_arm64.apk` answers 404, while the app's update check stays on the newest release that has an APK.

| Release | Built for |
|---|---|
| `<tag>-ut` | the first build of a sing-box tag |
| `<tag>-ut.2`, `.3`, … | later builds of the same tag: a sing-box-lx update, or a change to this repository |

Each is published as a full release marked latest. If one turns out bad, point latest back at the previous release: `gh release edit <tag> --latest` (its files then answer `releases/latest/download/`; the Android and macOS clients take the newest release that has their file, so mark the bad one as a draft to hide it from them).

## Old releases

`prune-releases` runs every Monday. It keeps the releases of the newest two sing-box versions (alpha, beta and final versions count alike), deletes the older ones and lists them in the run's summary. **Actions → prune-releases → Run workflow** only lists them, or deletes them at once with `delete`. Deleted files cannot be restored; git tags stay. Releases with other names and drafts are left alone. Nothing is deleted while a build or update of `main` runs, or when the release marked latest belongs to an older version.

The previous version stays as the way back from a bad first build, and for the clients: their update checks pass over a release that lacks their file.

## Green and red

Every workflow has two results. Green: nothing to do. Red: something has to be fixed. The Telegram message starts with ✅ or ❌ accordingly, and the last job of a build, `Result`, names what is wrong.

| Red | Where it is written up |
|---|---|
| A core check, the promotion or publishing failed; there is no release | issue `自动更新失败：…` or `构建失败：…` |
| The release is out but lacks a client's file or the dashboard | issue `发布缺文件`, closed when the newest release has the files |
| An update that failed still waits for a fix; the daily run stays red until then | the issue of that update |
| Releases have gone without a macOS package for 3 days as no runner was free | issue `发布缺文件` |
| A test run could not test macOS as no runner was free | the run: start it again before merging |

These are green, with a notice at most: a macOS package that waits for a runner, a patch applied with a 3-way merge, a tested update that was not committed because `main` moved meanwhile (the next run repeats it), and a build without the optional Windows certificate.

Downloads are repeated when the network fails (`scripts/retry.sh`). Tests are not: one that fails now and then is broken and gets fixed.

## When an update fails

Hand the issue's link to whoever fixes the build. Once the fix is on `main` and its build passes, the update retries the same change at once (and at the next daily run otherwise); closing the issue makes it retry as well. The issue closes itself when the change passes, not when the fix's own build passes: that build uses the current pins. To retry by hand, run **Actions → update → Run workflow**.

The issue opens with the failure's type (patch conflict, build, link, unit test, interop, examples, Android, network) and where to start for each. A patch whose context merely moved is applied with a 3-way merge against the versions in `patches/BASE` and does not fail the update; the run then carries a notice with the patch's name.

The workflow commits to `main` itself, so pull before pushing your own changes:

```bash
git pull --rebase
```

## Quick test runs

A push to any branch other than `main` and `dashboard-pages` runs the `test` workflow instead of a release build: vet, unit tests, the linux/amd64, linux/arm64 and windows/amd64 binaries, the Xray interop test and the client examples. Android, SFW, macOS and the dashboard build only when their own inputs changed against `main` (all of them for another sing-box tag, or for a change to `patches/deps/`, `scripts/prepare.sh` or `scripts/patch-deps.py`). Nothing is published and no issue is opened; a merge into `main` triggers publication only for paths matched by `build.yml`.

```bash
git switch -c test/my-change
git push -u origin test/my-change
```

**Actions → test → Run workflow** does the same for any branch, and can try another sing-box tag or sing-box-lx commit (`upstream_ref`, `lx_ref`) or pick the optional jobs (`parts`: `auto`, `none`, or any of `android sfw macos dashboard`).

## Patched Go dependencies

A fix that belongs in a Go dependency, such as quic-go, goes in `patches/deps/<module path>/NNNN-<topic>.patch` (paths relative to the module root). `prepare.sh` runs `scripts/patch-deps.py`: it downloads the version `go.mod` requires from the module proxy, checks it against `go.sum`, unpacks it into `work/third_party/<module path>`, applies the patches and adds a `replace` to `go.mod`. `.ut-refs` lists the patched modules (`DEPS_PATCHED`). Mark added lines `// ut:` and keep each patch to the lines it fixes.

When the pin moves and a patch no longer applies, the build fails with a `patch-deps:` line. If the new version fixes the problem, delete the patch (and its folder when empty); otherwise regenerate it on the new version.

## A new sing-box minor version

sing-box-lx keeps one branch per sing-box minor version (`lx-1.15` now). When sing-box moves to the next minor version, the update fails until `LX_BRANCH` in `.github/workflows/update.yml` names lx's new branch.

## A new Xray version

The interop test pins Xray (`XRAY_VERSION` in `build.yml`) because server defaults change between releases. Change the pin and push; the build shows whether the test still passes.

## Secrets

| Secret | Required | Purpose |
|---|---|---|
| `ANDROID_KEYSTORE_BASE64` | ❌ | Base64 of the keystore that signs the APK. Without it each run uses a throwaway key; once a release was signed with a real key, a missing one fails the build |
| `ANDROID_KEYSTORE_PASS` | with the keystore | Keystore password |
| `ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASS` | ❌ | Key alias (default: the first key in the keystore) and key password (default: the keystore password) |
| `WINDOWS_SIGNING_P12_BASE64`, `WINDOWS_SIGNING_P12_PASS` | ❌ | Base64 and password of the PKCS#12 certificate that signs the Windows client. Without it each run uses a throwaway self-signed certificate, and every update in the app asks about a **Signature mismatch** |
| `TG_BOT_TOKEN`, `TG_CHAT_ID` | ❌ | Telegram summary of every build, successful or not |

`scripts/make-keystore.sh` creates a keystore with openssl and prints the two values to store. Keep the keystore: without it, later APKs cannot update installed ones. `scripts/make-windows-cert.sh` does the same for the Windows certificate (self-signed, which the client accepts as long as the app and its service share it).

GitHub disables scheduled workflows after 60 days without repository activity; re-enable it on the Actions page.

# AGENTS.md

## Project overview

- sing-box-ut: builds a pinned sing-box tag with a native VLESS + XHTTP client and split upload/download servers (Xray `downloadSettings`), plus a Cloudflare WARP mode for upstream's `masque-client` endpoint (Xray `masqueSettings.warp`), so clients can drop xray-core. Human docs: [README.md](README.md). The user works in Chinese; the full decision log is [docs/NOTES.zh-CN.md](docs/NOTES.zh-CN.md).
- Type: fork/customization kept as patches, not a fork. Each build is: upstream SagerNet/sing-box at the tag in `upstream.ref` + files copied from Leadaxe/sing-box-lx at the commit in `lx.ref` + `overlay/` + `patches/*.patch`. A daily workflow moves the two pins after testing.
- Stack: Go (the version upstream's workflow installs, 1.27.4 for `v1.15.0-alpha.17`), bash, python3 for the interop test, GitHub Actions.
- Outputs, all named `sing-box_<version>_<os>_<arch>.<ext>` (`_` only between fields; keep it that way, `upsing.sh` and users depend on it): Linux `.deb` and `.tar.gz` (amd64, arm64), Windows `.zip` (amd64, arm64), Android `.apk` (arm64); plus upstream's Windows GUI client SFW as `SFW_<version>_windows_<arch>.exe` (amd64, arm64; same fields, another product name), published as prereleases `<upstream tag>-ut`, `-ut.2`, `-ut.3`, … (one per build).

## Commands

Run from the repository root.

| Task | Command |
|---|---|
| Assemble the source | `scripts/prepare.sh work` (pins from `upstream.ref`, `lx.ref`; `UPSTREAM_REF=v…` and `LX_REF=…` override) |
| Build | `scripts/build.sh work sing-box` (cross: set `GOOS`, `GOARCH`) |
| Vet | in `work/`: `go vet -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" ./option/ ./common/badh2/ ./common/lxtrace/ ./common/tls/ ./common/quicparams/ ./transport/http/ ./transport/masque/ ./transport/v2ray/ ./transport/v2rayxhttp/ ./protocol/masque/ ./protocol/vless/...` (the list in `build.yml`) |
| Test | same packages with `go test -count=1 -race -tags … -ldflags "$(cat release/LDFLAGS)"` (without the ldflags, packages that link `service/oomkiller` fail to link since alpha.14) |
| Single test | in `work/`: `go test -count=1 -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" ./transport/v2rayxhttp/ -run TestDownloadSplit -v` (add `-ldflags "$(cat release/LDFLAGS)"` for `./protocol/masque/`) |
| WARP end to end (local fake edge) | in `work/`: `go test -count=1 -race -tags "with_quic,with_utls,badlinkname,tfogo_checklinkname0" ./protocol/masque/ -ldflags "$(cat release/LDFLAGS)" -run TestWARP -v` |
| Interop | `test/interop/run.sh ./sing-box xray-bin/xray` (ends with `PASS`; one case: add `stream-up:h3`) |
| Client examples | `python3 test/check-examples.py ./sing-box` (ends with `PASS`) |
| Pack a .deb | `scripts/package-deb.sh work sing-box amd64 1.15.0-alpha.17-ut out.deb` |
| Would a new lx commit change the copied files? | `scripts/lx-diff.sh $(cat lx.ref) <new sha>` |
| Preview the Telegram message / failure issue | `DRY_RUN=1 … scripts/notify-telegram.sh`, `DRY_RUN=1 … scripts/report-issue.sh` (variables listed in each script) |
| Regenerate the last patch | edit files in `work/`, then `git -C work add -N . && git -C work diff > patches/0004-masque-warp.patch`. Overlay files edited in `work/` show up in that diff too: copy them back to `overlay/` and leave them out of the patch |
| Move all patches to a new upstream tag (what a `补丁冲突` issue needs) | clone the tag, copy the lx files (`scripts/lx-files.py`) and `overlay/`, commit that as a base; apply the patches one by one, fixing and committing each (`git add -A`: new files too); write each patch as the diff between consecutive commits, the last one restricted to its upstream files; set both lines of `patches/BASE` to the tag and lx commit used; then a fresh `prepare.sh` must apply everything without `PATCH_3WAY` |
| Regenerate an earlier patch (e.g. 0002) | move the later patches out of `patches/`, `prepare.sh` (now that patch is the last), edit and regenerate it as above, move the later patches back, then a fresh `prepare.sh` must still apply them all |
| CI | push to main (builds and releases), Actions → `build` → Run workflow, Actions → `update` → Run workflow (the daily update, now) |

## Repository map

- `patches/BASE` — the upstream tag and lx commit the patches were generated on. `prepare.sh` retries a patch that does not apply with `git apply --3way` against those versions (fetched into the tree): moved context merges by itself (a `::warning::`, the patch in `PATCH_3WAY` of `.ut-refs`), a real conflict fails with the conflicted files. Keep it in step with the patches.
- `upstream.ref` — the sing-box tag. `lx.ref` — full SHA of the sing-box-lx commit files are copied from. Both are moved by the daily update. `lx-files.txt` — which lx files are copied; `scripts/lx-files.py` applies it (used by `prepare.sh` and `lx-diff.sh`).
- `patches/0001-upstream-seams.patch` — five upstream files: `constant/v2ray.go`, `option/v2ray_transport.go`, `option/vless.go`, `transport/v2ray/transport.go`, `protocol/vless/outbound.go`.
- `patches/0002-lx-xhttp-download.patch` — the download endpoint, on the copied lx files (`transport/v2rayxhttp/`, `option/v2ray_xhttp*.go`). To change download behaviour, start in `transport/v2rayxhttp/download_ut.go`.
- `patches/0003-xhttp-quic-params.patch` — `quic_params` (QUIC congestion control over HTTP/3): the option field in `option/v2ray_xhttp.go`, the parse call in `client.go`, and in `http3.go` a `newHTTP3TransportUT` that installs the controller after each dial (`newHTTP3Transport` keeps its signature for lx's tests). The logic is in `overlay/transport/v2rayxhttp/quic_params*_ut.go` and `overlay/option/v2ray_xhttp_quic_ut.go`.
- `patches/0004-masque-warp.patch` — five upstream files: `option/masque.go` (the `warp` and `quic_params` fields), `protocol/masque/client.go` (calls `newClientUT`), `transport/http/client.go` + `client_h3.go` (`HTTP3UT` options: QUIC dial, extra SETTINGS, draft datagrams), `transport/masque/client.go` (`:protocol`, static addresses). Logic in overlay: `protocol/masque/warp_ut.go` (validation, option rewriting, keys, client certificate), `transport/http/client_ut.go` + `client_h3_ut.go`, `transport/masque/client_ut.go`, `option/masque_ut.go`.
- `overlay/common/quicparams/` — `quic_params` parsing and controllers, shared by XHTTP (`overlay/transport/v2rayxhttp/quic_params*_ut.go` are thin wrappers, so `0003` did not change) and masque-client. `option.QUICParamsOptions` is in `overlay/option/quic_params_ut.go`; `V2RayXHTTPQUICParamsOptions` is an alias of it.
- `overlay/cmd/internal/build_libbox/ut_tags.go` — appends `with_xhttp` to libbox's tags.
- `overlay/common/lxsniffguard/`, `overlay/common/lxdatagram/`, `overlay/adapter/carrier_ut.go` — stubs of lx-only APIs the copied XHTTP code calls. They return nil / pass through, which sing-box-lx itself treats as "feature off", so behaviour equals lx with that feature unset. When lx's XHTTP gains a call into another lx-only package, add the symbol here (and exclude lx tests that need the real thing via `!name` in `lx-files.txt`).
- `scripts/prepare.sh`, `build.sh`, `package-deb.sh`, `go-version.sh` — used by the workflow and by hand; keep them the single source of build logic. `fetch-cronet.sh` — prebuilt `libcronet.so` / `.dll` for the naive outbound. `make-keystore.sh` — one-time APK signing key. `notify-telegram.sh` — the build summary message (`DRY_RUN=1` prints it). `android-client.sh` — checks out the sing-box-for-android commit that matches the version being built: the entry in `android-client.ref` (fetched by SHA), else the dev commit titled `Bump version <version>`, else the pinned commit for stable versions only; an alpha with neither fails right there.
- `scripts/set-version.sh` — the `-ut` version for SFA and SFW, see Gotchas.
- `scripts/desktop-client.sh` + `desktop-client.ref` — the same selection as `android-client.sh` for sing-box-for-desktop (SFW), plus its submodules (dashboard, which has its own). `make-windows-cert.sh` — optional stable signing certificate (secrets `WINDOWS_SIGNING_P12_BASE64` / `_PASS`).
- `test/interop/` — `run.sh` (cases `MODE:SCENARIO`), `gen.py` (configs: `plain`, `full`, `h3`, `brutal`), `tcp_tap.py` (the "download server", TCP and UDP relay with a log).
- `test/naive-start.sh` — checks a build starts a naive outbound (compiled in, library loads).
- `examples/` — sanitized configs. `sing-box-client-minimal.jsonc` (fewest fields that connect), `sing-box-client.jsonc` (every effective field, defaults and behaviour as `//` comments, alternatives commented out), `sing-box-warp-minimal.jsonc` and `sing-box-warp.jsonc` (the same pair for masque-client `warp`) are the 1st to 4th ```jsonc block of both READMEs; the zh README translates the comments, never the JSON. `test/check-examples.py` enforces that and runs `sing-box check` on all four (masque-client as an endpoint, with throwaway WARP keys for `<WARP_PRIVATE_KEY>` / `<WARP_PUBLIC_KEY>`). A new client option goes into the complete example with a terse comment (default, constraint, Xray name); a removed or Xray-only setting goes into the READMEs' "without a counterpart" table. `xray-server.json`: validate with `xray run -test`.
- `.github/workflows/build.yml` — modes `release` (push/dispatch), `candidate` and `backfill` (called by `update.yml`; input `backfill` lists `apk` / `sfw`); jobs resolve, test, binaries, interop, android, windows-client-source, windows-client, promote, release, report, notify. SFW: `windows-client-source` (Linux) runs `prepare.sh` + `desktop-client.sh`, appends `with_xhttp` to `release/DEFAULT_BUILD_TAGS_WINDOWS` (what `build_boxdd` reads) and tars the tree with `.git`; `windows-client` (windows-latest) mirrors upstream's `build_windows_client`: `pnpm package:win`, which builds the daemon from `../..` of `clients/desktop`. Never blocks a release; backfilled like the APK.
- `.github/workflows/update.yml` + `scripts/auto-update.sh` — the daily update. `scripts/report-issue.sh` — the failure issue: job logs fetched with curl (newer `gh api` refuses output with escape sequences), cleaned of control characters, and a `问题类型` section that classifies the failure (patch conflict, lx file list, build, link, unit test, interop, examples, Android, network) with where to start. `scripts/next-release-tag.sh` — `-ut.N` numbering.

## Conventions

- Lines added to copied lx files carry a `// ut:` comment. New code goes in `*_ut.go` / `*_ut_test.go` files. Do not reformat existing lx lines.
- lx files are copied verbatim; changes to them go into a patch, never into `lx-files.txt` tricks.
- Commits: Conventional Commits in English. Author and committer `10ta <84114181+10ta@users.noreply.github.com>`. Changes reach the repository as one `git format-patch` file per delivery.
- Shell commands given to the user must run in fish as root (no bash-only syntax, no sudo).

## Architecture & invariants

- The download endpoint is a second `*Client` built by `NewClient` from `download` options; only its `newRequest`, xmux pool and `Close` are used.
- Nothing is inherited from the upload side except the dialer and the session id (same as Xray).
- Mode with `download`: `stream-one` is an error; `auto` → `packet-up`, or `stream-up` under REALITY. Resolved before the placement checks.
- masque-client `warp` (HTTP/3 only): `newClientUT` runs once the HTTP version is resolved and rewrites the options: path `/`, `Host` header = `warp.host`, `disable_version_fallback` on, TLS built from the keys (`insecure` + `certificate_public_key_sha256` pin + generated client certificate, `disable_sni` when `server_name` is empty). Insecure only drops the CA check; the pin still runs, and without insecure `disable_sni` would add a host name check that Cloudflare's certificate fails. Refused at load: version 1/2 (or no QUIC), username/password, path, advertise_routes, Host/Capsule-Protocol headers, and the TLS fields the keys replace. Without `warp` the endpoint is upstream's; `quic_params` is the only addition.
- WARP on the wire, taken from usque and Xray (not checked against Cloudflare by us): `:protocol cf-connect-ip`, SETTINGS `0x276: 1`, 20-byte QUIC connection IDs (own `quic.Transport`), no ADDRESS_REQUEST, no User-Agent by default (upstream already sends none). Cloudflare announces only `0x276`, not H3_DATAGRAM, so quic-go does not route datagrams to the stream: `http3DraftDatagramStream` reads them off the QUIC connection (sending through the stream works as is).
- `quic_params` only changes what the client sends (sing-quic's Brutal / BBR via `quic.Conn.SetCongestionControl`, like its Hysteria 2 client). Unset keeps quic-go's default (Xray defaults to BBR; we do not, to keep behaviour unchanged). Parsed for every HTTP version so bad values fail at load; outside HTTP/3 it is ignored with a warning.
- `xmuxRelease.next` chains the download connection's release; every release path must stay idempotent and release both.
- Build tags: Linux = upstream `DEFAULT_BUILD_TAGS` + `with_purego`, Windows = `DEFAULT_BUILD_TAGS_WINDOWS`, both + `with_xhttp`, `CGO_ENABLED=0`. The naive outbound is compiled in and loads Cronet at run time: next to the binary, `LD_LIBRARY_PATH`, `/usr/local/lib`, `/usr/lib`. The .deb installs `/usr/lib/libcronet.so`; the Windows zip carries `libcronet.dll`.
- `prepare.sh` stages everything before the last patch, so `git diff` in the tree is exactly that patch. It never commits: libbox reads its version from `git describe`.
- Package version `X~alpha.N+ut[.M]` sorts above the official package of the same tag, above earlier `-ut` builds, and below the next tag.
- Daily update order: (1) newer sing-box tag, (2) newer lx commit; the first that needs a build is the run's candidate; (3) otherwise backfill of the newest release's APK and SFW installer (whichever it lacks; SFW only if that release's commit has `scripts/desktop-client.sh`). An lx move that changes none of the selected files is committed straight to main without a build.
- A candidate is built from main's scripts with the new pins passed in (no branch is pushed). Only if test, binaries and interop pass does `promote` commit the pins to main, and only if main is still the commit the candidate started from; otherwise it postpones.
- Failed candidates: one open `auto-update` issue per change (title = `自动更新失败：<subject>`), carrying `<!-- ut-base: SHA -->`. `auto-update.sh` skips a change whose issue records the current main; a new main commit or closing the issue re-enables it. A passing candidate closes its issue.
- Pushes made with `GITHUB_TOKEN` do not trigger workflows. That is relied on: the promote commit and silent lx bumps must not start a second build.

## Do not

- Do not hand-edit `upstream.ref` or `lx.ref` to an untested value: a push to main releases whatever they say. Let the daily update move them, or test the new value with `UPSTREAM_REF`/`LX_REF` first.
- Do not try to auto-copy more lx files to satisfy new imports. Tried on 2026-11-13: lx's new code reaches into lx's own config section (`option.Options.LX`), which lives in modified upstream files. Stub the feature instead.
- Do not copy `common/lxtrace/*_lx.go` or `protocol/vless/encryption/lx_vision*`: they need lx-only symbols.
- Do not carry lx's `DialedThroughDetour: tls.DialedThroughDetour(...)` line into the seams patch: the function does not exist upstream.
- Do not edit upstream's `sharedTags` line in `build_libbox/main.go`; it changes often. Use the overlay file.
- Do not switch the interop test to the latest Xray release without running it: server defaults change between releases.
- Do not commit scratch `go.mod` edits or build outputs (`work/`, `sing-box`, `xray-bin/`, `xray.zip`, `dist/`).

## Config & secrets

- Repository secrets, all optional: `ANDROID_KEYSTORE_BASE64`, `ANDROID_KEYSTORE_PASS`, `ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASS`, `WINDOWS_SIGNING_P12_BASE64`, `WINDOWS_SIGNING_P12_PASS`, `TG_BOT_TOKEN`, `TG_CHAT_ID`. See [README → Update & Maintenance](README.md#-update--maintenance).
- The interop test uses fixed dummy UUIDs and generates VLESS encryption keys and a TLS certificate at run time.
- User-facing options: [README → Configuration](README.md#-configuration).

## Deployment & environments

- Releases are prereleases created by the `build` workflow on GitHub-hosted `ubuntu-latest`: on pushes to main that change build inputs, on demand, and when the daily update promotes a candidate.
- Pinned inputs: sing-box tag (`upstream.ref`), lx commit (`lx.ref`), lx branch to follow (`LX_BRANCH` in `update.yml`), Xray `v26.11.9` (`XRAY_VERSION` in `build.yml`), gomobile (upstream's `make lib_install`), the Android client and the desktop client (each client's `dev` commit "Bump version <version>").

## Before you finish

- [ ] `scripts/prepare.sh` succeeds on a clean checkout; vet and tests pass in the tree.
- [ ] `test/interop/run.sh` ends with `PASS`.
- [ ] `test/check-examples.py` ends with `PASS` (any change to options or the examples).
- [ ] After editing files in `work/`: the last patch is regenerated and a fresh `prepare.sh` still applies everything.
- [ ] Docs synced: if commands, config keys or behaviour changed, update `README.md`, `README.zh-CN.md` and this file together.

## Gotchas

- `download` takes transport options only. `uuid`, `encryption`, `flow` there are rejected as unknown fields: there is one VLESS handshake per connection, and both halves must reach the same Xray inbound.
- Vision (`xtls-rprx-vision`) is not supported for now. Xray 26.11.9 rejects a flow-less client when its account, or a `flow` at the inbound `settings` level, asks for one.
- `finalmask.quicParams`: only its congestion control is supported (`quic_params`); lx hard-codes the rest of `quic.Config` (windows etc.).
- Since alpha.14 upstream's HTTP/3 client refuses a CONNECT-IP tunnel when the server's SETTINGS lack Extended CONNECT. Cloudflare's edge does not announce it, so WARP mode sets `SkipExtendedConnectCheck`. quic-go's server always announces it, so the fake edge cannot test the skip: only the options test checks the flag is set.
- A 3-way merge resolves moved context, not a change upstream made itself in another form: alpha.14 added the same `tlsConfig != nil` guard as lx's hunk in `0001`, in different lines, and that conflicts. Such a hunk is dropped by hand.
- masque-client (upstream's decoder) does not reject unknown fields inside nested objects (`tls`, `warp`, `quic_params`); only top-level ones. A misspelt `up_mbps` still fails, as brutal then lacks a rate.
- A quic-go HTTP/3 server starts its own datagram reader as soon as the client announces H3_DATAGRAM, even with the server's datagrams off. The fake WARP edge in `warp_quic_ut_test.go` therefore takes datagrams from the request stream; reading the QUIC connection there races with quic-go and fails most runs.
- Brutal's window is rate × RTT × 2: on bare loopback (RTT ≈ 0) it falls below one packet and every packet waits for a delayed ACK (2 MB at 8 Mbps took 39 s instead of 2 s). Tests put a delaying UDP relay in front (`delayedUDPRelay`); the interop case uses `up_mbps: 1000`.
- HTTP/3 with a `utls` block needs `common/tls/utls_client_std_lx.go` (in `lx-files.txt`); without it the config fails with "unsupported usage for uTLS".
- Xray 26.11.9: `freedom` blocks loopback targets unless `finalRules` allows them; the server's default `xPaddingBytes` is 100-1000 and a client range outside it gets HTTP 400.
- `curl --socks5-hostname` skips the proxy when `NO_PROXY` lists `127.0.0.1`; the test passes `--noproxy ''`.
- `git ls-remote | head -1` under `set -o pipefail` dies with SIGPIPE; the scripts use `sed -n 1p` forms.
- Android: upstream rewrites the client's dev branch (seen 2026-11-27 with alpha.14: every older alpha `Bump version` commit vanished). The orphaned commit still fetches by full SHA, so record it in `android-client.ref` (`<version> <SHA>`); the SHA is in the `Fetch the Android client` log of the last build with an APK.
- Android: the submodule commit upstream pins is only right for stable tags. For an alpha tag it is an older client that does not implement the new libbox interface (Kotlin: "does not implement abstract members"). Upstream builds alphas from the client's `dev` branch; `android-client.sh` picks the dev commit titled `Bump version <version>`.
- Android: the client repository ships upstream's own `app/release.keystore`; delete it before writing ours, or `keytool -genkeypair` fails with "Keystore was tampered with". Java must be 17; the app expects `app/libs/libbox.aar` and `app/release.keystore`, and reads signing values from `local.properties`. The APK keeps upstream's application id.
- SFW: the client refuses to package unsigned (`signing.local.json`, `forceCodeSigning`). Its daemon (`experimental/boxdd/authenticode_windows.go`) accepts an untrusted signer only if self-signed, valid now and marked for code signing, and requires app, daemon and update installer to share it; so the per-run throwaway certificate works, and the official in-app update is refused (signer mismatch). Versions: libbox and `build_boxdd` take the core version from `git describe --tags`, the SFW window and installer from `clients/desktop/version.json`; `scripts/set-version.sh` (after the client checkout, in the android and windows-client-source jobs) replaces the tag on HEAD with `v<release version>` and sets `version.json`, so both show `-ut.N`. `prepare.sh`'s own tree keeps the upstream tag. A backfill builds the release's commit, so steps using newer scripts are guarded with `hashFiles`. `package.ts` sets `GOTOOLCHAIN` to `version.json`'s `go_version`.
- Where proxy.golang.org is unreachable, see "踩过的坑" in [docs/NOTES.zh-CN.md](docs/NOTES.zh-CN.md) for a GitHub-only way to build. There, Windows binaries and the `with_openvpn,with_openconnect` tags cannot be built.

## Current focus

- 2026-11-15: the first daily run tried lx `797433f` and failed as expected (issue #1): lx changed a context line of `conn.go`, and its XHTTP now calls lx.sniff_guard (`common/lxsniffguard`, `common/lxdatagram`, `adapter` carrier helpers). Fixed by stubs in `overlay/` and a rebased `0002`; `lx.ref` moved to `797433f`. Verified locally: vet, tests with -race, all six interop cases, naive start, cross-compile for windows/android.
- The log fetch of `report-issue.sh` returned nothing in that run; the cause is unknown (the error was discarded). It now retries, names the failed step, and writes the fetch error into the issue. Check the next issue it opens.
- The user runs the Linux and Android builds against the real two-server deployment behind Caddy; Windows is untested.
- 2026-11-20: added `quic_params` (patch `0003`, interop case `stream-up:brutal`). Verified locally: vet (linux/windows/android), tests with -race, `sing-box check`. The new interop case has not run yet (no Xray binary in that environment): check it in the first CI run, then on the real deployment with H3 upload through the CDN.
- 2026-11-26: added masque-client `warp` (Cloudflare WARP / Zero Trust over MASQUE, HTTP/3) and moved `quic_params` to `common/quicparams` for XHTTP and masque-client (patch `0004`). Verified locally: vet (linux, windows, android, no `with_quic`), tests with -race, the WARP end-to-end test against the fake edge (mutation-checked: dropping draft datagrams, `cf-connect-ip` or SETTINGS `0x276` each fails it), `check-examples.py`, all seven interop cases (the first local run of `stream-up:brutal`). Not verified: a real Cloudflare edge; the user tests that with a Zero Trust registration that already works in Xray. Next, if wanted: HTTP/2 (`version` 2) for WARP, see `docs/NOTES.zh-CN.md`.
- 2026-11-27: the APK of ut.6 failed (`ProxyService` lacks `createAutoRedirect`): upstream rewrote the client's dev branch, `android-client.sh` found no `Bump version 1.15.0-alpha.13` and fell back to the 1.14.4 client. Fixed with `android-client.ref` (alpha.13 → `07376b1`, fetches by SHA, checked locally) and a hard failure for alphas instead of the fallback. sing-box alpha.14 is out: `0001` no longer applies (`protocol/vless/outbound.go`), and it brings quic-go 0.66 and Go 1.27; expect the daily update to open an issue for it.
- 2026-11-27: moved to sing-box `v1.15.0-alpha.14` (issue #2). `0001`: dropped the tls-dialer guard upstream now has. `0004`: rebuilt on the new HTTP/3 client (connection pool with `http3Conn`, `dialOffer`), plus `SkipExtendedConnectCheck`; the WARP test follows `NewClientWithTLS`'s new `domainResolver` argument. lx `4f13ce0` still compiles unchanged. Tests need the release ldflags now (CI too). Against future updates: `patches/BASE` + 3-way retry in `prepare.sh`, issue logs via curl, and a failure-type section in the issue. Verified locally on alpha.14: fresh prepare, vet (linux, windows, android, no `with_quic`), tests with -race, WARP mutation check, `check-examples.py`, all seven interop cases; the 3-way retry against a fake upstream (moved context in `0001` and in the last patch: merged with the warning; overlapping change: fails with the file). Not verified: Android APK and the issue report with real logs (both run in CI only).
- 2026-12-07: moved to sing-box `v1.15.0-alpha.17` (issues #3, #4: alpha.16 and .17 both failed on `0004`). Upstream added a `codec quic.PacketCodec` argument to its QUIC dials; the `qtls.DialEarly` line that `0004` replaces now ends in `, nil`. Fixed the patch context and the overlay's `dialQUICUT` (passes `nil` too). `0001`'s files and lx are unchanged between alpha.14 and .17. Android client `c9ca21f` recorded in `android-client.ref` (dev was rewritten again). Verified locally before builds were stopped on this machine: prepare without 3-way, vet, tests with -race (WARP end to end included). Not verified: binaries, interop, examples, APK (left to CI).
- 2026-12-10: added SFW (upstream's Windows client) to releases: jobs `windows-client-source` + `windows-client`, `scripts/desktop-client.sh`, `desktop-client.ref` (alpha.17 → `b4cfebe`). Checked locally: `desktop-client.sh` on the alpha.17 tree picks `b4cfebe` (version.json 1.15.0-alpha.17, go1.27.4), the workflow parses, `notify-telegram.sh` dry run, `make-windows-cert.sh` output. Not verified: the Windows job itself (first CI run) and the installer on a real machine. Later the same day: the first build ran and the user installed it; added the SFW backfill (mode `apk` → `backfill`) and the `-ut` version in SFA/SFW (`set-version.sh`, tested on a scratch repo); verified by the next CI run.
- This machine must not compile or run tests (too weak: a build filled the 1.1 GB `/tmp` tmpfs). Edit only; CI verifies.
- Decided: no Vision; GPL-3.0-or-later; route "upstream tag + copied lx files + patches"; both pins moved only by tested promotion; lx-only features reached from copied files are stubbed, never copied.

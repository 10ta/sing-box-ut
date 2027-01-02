# sing-box-ut · Agent guide

## Baseline / 工作基线

以当前 `main` 文件树为基准。Hachimi 的计划只看 [protocol/NOTES.md](protocol/NOTES.md)。除非用户明确要求历史调查，不查提交历史，也不依据历史、旧版本或旧会话推断需求。用中文沟通。

Use the current `main` snapshot, the user's current request and their uncommitted changes. Inspect the source, tests, pinned dependencies, workflows and current documentation. For Hachimi, `protocol/NOTES.md` is the only backlog. It is not evidence that a planned feature exists. If intent is missing, ask rather than reconstruct it.

Do not consult Git history (`log`, `blame`, `reflog`, historical diffs), other refs, old releases, comparisons, PRs, issues, CI archives, previous chats or memory to infer design intent. Do not fetch or deepen history for context. Only use historical material when explicitly requested, within the requested scope. Checking the current revision, working-tree diffs, local changes made for a delivery, and the exact build inputs pinned by the current tree is fine. Do not reset user changes or publish, rewrite refs or delete assets without explicit authorization.

Keep documentation in the present tense. Remove completed items from the backlog. Give each open item a priority, reason and verifiable outcome. For excluded directions record only the direction and status. Do not add a changelog, field anecdotes, deployment identifiers or secrets.

## Commands

Run from the repository root.

| Task | Command |
|---|---|
| Assemble the source | `scripts/prepare.sh work` (pins from `upstream.ref`, `lx.ref`; `UPSTREAM_REF=v…` and `LX_REF=…` override) |
| Build | `scripts/build.sh work sing-box` (cross: set `GOOS`, `GOARCH`) |
| Vet | in `work/`: `go vet -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" ./option/ ./common/badh2/ ./common/badversion/ ./common/dialer/ ./common/listener/ ./common/lxtrace/ ./common/mambo/... ./common/quicparams/ ./common/reroute/ ./common/tls/ ./common/urltest/ ./common/windivert/ ./transport/hachimi/... ./transport/http/ ./transport/masque/ ./transport/v2ray/ ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/hachimi/ ./protocol/hysteria2/ ./protocol/masque/ ./protocol/vless/... ./protocol/wireguard/ ./service/api/`, then `go vet -unsafeptr=false -tags … ./daemon/` (upstream's debug crash trips `unsafeptr`; the list in `build.yml`) |
| Test | same packages with `go test -count=1 -race -tags … -ldflags "$(cat release/LDFLAGS)"` (without the ldflags, packages that link `service/oomkiller` can fail to link) |
| Single test | in `work/`: `go test -count=1 -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" ./transport/v2rayxhttp/ -run TestDownloadSplit -v` (add `-ldflags "$(cat release/LDFLAGS)"` for `./protocol/masque/`) |
| WARP end to end (local fake edge) | in `work/`: `go test -count=1 -race -tags "with_quic,with_utls,badlinkname,tfogo_checklinkname0" ./protocol/masque/ -ldflags "$(cat release/LDFLAGS)" -run TestWARP -v` |
| Interop | `test/interop/run.sh ./sing-box xray-bin/xray` (ends with `PASS`; one case: add `stream-up:h3`) |
| Client examples | `python3 test/check-examples.py ./sing-box` (ends with `PASS`) |
| Hachimi with two entrances | `python3 -I test/hachimi-split-lab.py smoke --binary ./sing-box` (loopback, seconds); as root, every host in a namespace: `python3 -I test/hachimi-split-net.py --binary ./sing-box --modes HH --jobs 4` (one part: `--exit B --part up`; modes with M need `--mimic`; `--complete` fails on whatever was asked for and could not run); `--self-test` checks the tool, without root |
| Hachimi evidence | `python3 -I test/hachimi-evidence-lab.py --self-test`; as root: `python3 -I test/hachimi-evidence-lab.py --binary ./sing-box --output NEW_DIRECTORY` (three runs, one report from the server's files; ends with `PASS`; format: `test/hachimi-evidence.schema.json`) |
| Measure hachimi with two entrances | `python3 -I test/hachimi-split-eval.py --self-test` (seconds); as root: `python3 -I test/hachimi-split-eval.py --binary ./sing-box --output NEW_DIRECTORY --modes HH --scenario 1m udp --variant full no-fec --repeat 3` (ends with a table; `run.json` of each run follows `test/hachimi-split-eval.schema.json`) |
| Pack a .deb | `scripts/package-deb.sh work sing-box amd64 1.15.0-beta.5-ut out.deb` |
| Review what the reference projects changed (every 3 days) | the `upstream-review` skill in `.claude/skills/`; `scan.sh` there lists the new commits, the pins that fell behind and projects missing from its `sources.tsv` |
| Record a direction, a result, a merge, a release, a deployment or a decision in the development tree | section 7 of the same skill, in the same piece of work and before reporting. Then, with `UT_TREE` set to the private directory of the tree: `.claude/skills/upstream-review/tree.py index` and `tree.py check --repo .`, which has to end with `ok`. Without that directory: say what should be recorded |
| Would a new lx commit change the copied files? | `scripts/lx-diff.sh $(cat lx.ref) <new sha>` |
| Preview the Telegram message / failure issue | `DRY_RUN=1 … scripts/notify-telegram.sh`, `DRY_RUN=1 … scripts/report-issue.sh` (variables listed in each script); the release notes' client paragraphs: `scripts/attach-clients.sh notes < file-names` |
| Regenerate the last patch | edit files in `work/`, then `git -C work add -N . && git -C work diff > patches/0010-update-version.patch`. Overlay files edited in `work/` show up in that diff too: copy them back to `overlay/` and leave them out of the patch |
| Move all patches to a new upstream tag (what a `补丁冲突` issue needs) | clone the tag, copy the lx files (`scripts/lx-files.py`) and `overlay/`, commit that as a base; apply the patches one by one, fixing and committing each (`git add -A`: new files too); write each patch as the diff between consecutive commits, the last one restricted to its upstream files; set both lines of `patches/BASE` to the tag and lx commit used; then a fresh `prepare.sh` must apply everything without `PATCH_3WAY` |
| Patch the dashboard | after `prepare.sh work`: `scripts/client.sh desktop work && scripts/dashboard.sh work/clients/desktop/dashboard` (build: in that directory, `pnpm install --frozen-lockfile && pnpm generate && pnpm lint && pnpm lint:css && pnpm test && pnpm build`, as the `dashboard` job) |
| Regenerate the dashboard patch | edit in `work/clients/desktop/dashboard`, then `git -C work/clients/desktop/dashboard diff > dashboard/patches/0001-ut-features.patch`; edited `src/ut/` files are untracked there: copy them back to `dashboard/overlay/src/ut/`. If the dashboard commit moved, set `dashboard/BASE` to it. Check on a clean checkout that `dashboard.sh` applies without the 3-way warning |
| Regenerate an earlier patch (e.g. 0002) | move the later patches out of `patches/`, `prepare.sh` (now that patch is the last), edit and regenerate it as above, move the later patches back, then a fresh `prepare.sh` must still apply them all |
| CI | a push matching the build paths on main can publish a release; other development branches except `dashboard-pages`, e.g. `test/<topic>` (the `test` workflow: core checks on linux/amd64, linux/arm64, windows/amd64, optional jobs only when their inputs changed, no release); Actions → `build` / `test` / `update` → Run workflow |

## Current source map

`upstream.ref` selects the sing-box tag. `lx.ref` and `lx-files.txt` select the sing-box-lx snapshot and files. `scripts/prepare.sh` copies those files and `overlay/`, then applies `patches/*.patch` in name order. `work/` is generated, not the source of record. Determine the Go version with `scripts/go-version.sh work`.

| Area | Where to look | Invariants |
|---|---|---|
| VLESS / XHTTP | Patches 0001–0003, `overlay/transport/v2rayxhttp/`, [XHTTP](docs/xhttp.md) | One VLESS handshake. The two transports share a dialer and session ID, not pools. Release both pools idempotently. Keep copied lx files verbatim; use the lx stubs in `overlay/common/` and `overlay/adapter/` for optional APIs. |
| WARP / HTTP/3 | Patch 0004, `overlay/protocol/masque/`, `overlay/transport/masque/`, `overlay/common/quicparams/`, [WARP](docs/warp.md) | Keep the default MASQUE path unchanged. Check key validation, certificate pinning, H3 settings and datagram dispatch on the local test edge. |
| Dashboard | Patches 0005–0006, `overlay/daemon/`, `overlay/common/urltest/`, `dashboard/BASE`, `dashboard/patches/`, `dashboard/overlay/src/ut/`, [dashboard](docs/dashboard.md) | Use the desktop client's pinned dashboard submodule. Preserve URL and sample headers, protobuf compatibility, per-node results and browser fallback. Keep `urltest`'s configured URL. A test without a URL of its own uses `experimental.ut_urltest_url` in every client; the dashboard sends its header only when a URL is set there. |
| Groups and rerouting | Patches 0007–0008, `overlay/protocol/group/`, `overlay/protocol/hysteria2/`, `overlay/common/reroute/`, [groups](docs/groups.md) | Preserve upstream behavior when unset. Rerouting moves new sessions; do not interrupt live streams. |
| Hachimi | Patch 0009, `overlay/option/hachimi_ut.go`, `overlay/protocol/hachimi/`, `overlay/transport/hachimi/`, `overlay/route/`, [guide](docs/hachimi.md) | Preserve plain interoperability with hysteria2 and the Meow v1 test vector. Keep the `!with_quic` stub. Use `HACHIMI_METER=1` for local traffic and migration measurements. Do not mix `path_selection` with `server_ports`. |
| Distribution | Patch 0010, `overlay/common/badversion/`, `scripts/`, `*-client.ref`, `android/overlay/`, `windows/`, `macos/`, [clients](docs/clients.md), [maintenance](docs/maintenance.md) | Keep release names, upgrade codes and signing identities consistent. Pin the Android, desktop and native Windows inputs separately. Never store signing material in the repository. |
| mambo | Patch `0009-mambo`, `overlay/common/mambo/`, `overlay/common/dialer/mambo_ut.go`, `overlay/common/windivert/`, `overlay/experimental/libbox/`, `test/mambo/`, `.github/workflows/mambo.yml`, [guide](docs/mambo.md) | A dial option: UDP to a server that runs the original Mimic. Never fall back to plain UDP: code that builds a `DefaultDialer` itself skips the option (WireGuard, Tailscale), so handle it there. On Android the root process of auto-redirect holds the connection; keep the platform interfaces unchanged, other clients implement them. Use the WinDivert of `common/windivert`; one handle cannot send and receive at once. Keep the wire behaviour in step with `docs/mambo-compat.md` and copy no Mimic code. `mambo.yml` tests against Mimic and publishes nothing. |
| UDP listeners without GSO | Patch `0009-listener-gso`, `overlay/common/listener/` | With `QUIC_GO_DISABLE_GSO=true` replies of a UDP inbound leave one by one, for a relay behind Mimic. Unchanged without it. |
| WireGuard start | Patch `0009-wireguard-start`, `overlay/protocol/wireguard/`, `test/wireguard-bind.sh` | A system interface whose peers are IP addresses comes up before the inbounds, so `bind_interface` can name it. Upstream starts it after them. |
| Go dependencies | `patches/deps/<module>/`, `scripts/patch-deps.py`, [maintenance](docs/maintenance.md#patched-go-dependencies) | Patch only the lines a fix needs, marked `// ut:`. The zip must match `go.sum`. Delete a patch once the pinned version fixes the problem. |

## Conventions

- Patches to upstream files insert, they do not modify: a replaced upstream line conflicts as soon as upstream touches it, an inserted one merges (3-way) unless upstream edits the lines right next to it. Replace a statement only when there is no other way, and add struct fields / literal keys as their own block after a blank line, so gofmt never realigns upstream's lines around them. Settings that upstream's constructor would need go in after it (see `newHTTP3ClientUT`).
- Lines added to copied lx files carry a `// ut:` comment. New code goes in `*_ut.go` / `*_ut_test.go` files. Do not reformat existing lx lines.
- lx files are copied verbatim; changes to them go into a patch, never into `lx-files.txt` tricks.
- Commits: Conventional Commits in English. Author and committer `10ta <84114181+10ta@users.noreply.github.com>`. Changes reach the repository as one `git format-patch` file per delivery.
- Shell commands given to the user must run in fish as root (no bash-only syntax, no sudo).
- Config examples given to the user are complete and ready to paste. Show the enclosing object and one neighbouring line, and write out every option of each object shown, including options that stay unchanged or keep their defaults in that step. Each step of a comparison then states its whole setting. Do not elide fields with `…` or comments. Only repository documentation replaces secrets with placeholders.

## Compatibility checks

- For lx imports, keep `common/lxtrace/*_lx.go` and `protocol/vless/encryption/lx_vision*` out of the file set. Do not introduce `tls.DialedThroughDetour` into the seams patch. Keep HTTP/3 uTLS support in `lx-files.txt`.
- A split XHTTP download accepts transport options, not a second UUID, encryption or flow. `stream-one` conflicts with `download`. Keep both halves on the same Xray inbound.
- The WARP local edge should read datagrams through its request stream. Installing a competing connection reader races HTTP/3. Validate certificate pinning independently of trust-store verification.
- Preserve the dashboard's `X-UT-URLTest-URL` and `X-UT-URLTest-Samples` headers, `GroupItem` extension fields 9001 and 9002, and streaming fallback. Check URL selection, quality results and rerouting separately.
- Keep the Android package ID and signing key. On Windows the app and service require the same signer. Keep macOS scripts compatible with Bash 3.2 and preserve config validation, rollback and DNS restoration. See the platform-specific guides for deployment constraints.

## Build and release constraints

`patches/BASE` records the upstream and lx inputs for three-way application. Check `.ut-refs` for `PATCH_3WAY`; regenerate drifted patches on clean inputs. Do not change the pins to untested values. `prepare.sh` adds `with_xhttp` to libbox; do not patch the upstream build tag list. Never commit local dependency workarounds, `work/`, release archives or binaries.

Use `.github/workflows/build.yml` for the package list, build tags, Xray version, artifact names and release paths. `test.yml` runs on development branches; `update.yml` can promote tested pins to `main` or backfill client assets. A run is green (nothing to do) or red (has to be fixed), nothing between: no step that passes with a warning, no repeated test, no `|| true` around a check; `scripts/retry.sh` is for network commands only; a new job goes into the `needs` of `verdict` and into `scripts/ci-verdict.sh`. A release does not wait for Android (`late-*` artifacts, `attach-android`): keep it out of the `needs` of `release` and `notify`. macOS packages are built by `macos.yml` through `scripts/macos-remote.sh`; a changed input of `macos.yml` must reach `main` before a branch can use it. `dashboard-pages` is a generated distribution branch. A push touching `scripts/`, `overlay/`, `test/` or other watched paths can publish even if a change is comment-only. Use a test branch for checks without publication.

`next-release-tag.sh` takes existing release names, not commit counts. Android's version code is the upstream code times 100 plus the build suffix (`-ut` = 1, suffix < 100). Preserve the release sequence and the signing keystore. Use `scripts/set-version.sh` for the clients. Client update endpoints and the dashboard depend on the repository address. See [maintenance](docs/maintenance.md) for secrets and retry rules.

## Development tree

The private development tree (path in `CLAUDE.local.md`) is the full record of the project: what is being done, why, how far it is, what was tried and what came of it. Start from its `README.md` and `index.md`. Work is not finished until the tree says so: change the stage of the node, add to the history and to the deployments, and judge the checks that the new data can answer. Finished nodes, judged checks and old values are never deleted or overwritten; `tree.py check` compares with the last commit and fails on it. When the tree and the repository disagree, find out which one is right before continuing. Nothing of the tree goes into this public repository.

## Verification

Check the diff and formatting. For code changes prepare a fresh tree and run relevant vet, race tests and interop cases. Use the pinned Xray build, keep loopback proxy tests independent of `NO_PROXY`, and do not claim external compatibility from a local test. For dashboard changes check a clean patch application, lint, type checking, tests and build. For documentation changes validate local links and both languages' example blocks. Update the English and Chinese guides together; keep JSONC blocks synchronized with `examples/` and `test/check-examples.py`.

For Hachimi changes check TCP and UDP loopback, the congestion simulation, path switching, pending writes and protocol compatibility. Check the real UDP byte counts separately from QUIC statistics. Report what ran, what failed and what still needs field validation. Do not backfill old test results as evidence.

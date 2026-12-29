#!/usr/bin/env bash
# Point the native Windows client's update check at this repository's releases
# (upstream's offers the official installer, which replaces the patched core).
# Our installers have the same name in every release, so the asset is looked up
# as SFW_windows_<arch>.exe and the download is cached under its version.
# patches/0010-update-version.patch makes a higher -ut.N count as newer.
# GitHub lists the releases of one day by tag as text, ut.9 before ut.13. The
# client takes the highest version of those it reads, so it has to read more
# than upstream's three.
# Fails when upstream's file no longer has the lines edited here.
#
# usage: scripts/windows-update.sh CLIENT_DIR REPOSITORY   (work/clients/windows 10ta/sing-box-ut)
set -euo pipefail
client=$(cd "$1" && pwd); repo=$2
case "$repo" in */*) ;; *) echo "windows-update: repository must be OWNER/NAME, got \"$repo\"" >&2; exit 1 ;; esac

python3 - "$client" "$repo" <<'PY'
import pathlib, sys
client, repo = pathlib.Path(sys.argv[1]), sys.argv[2]
def edit(name, pairs):
    path = client / name
    if not path.is_file():
        sys.exit(f"windows-update: {name} is gone; update this script")
    text = path.read_bytes().decode("utf-8")
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"windows-update: {name}: expected once, found {text.count(old)} times: {old}")
        text = text.replace(old, new)
    path.write_bytes(text.encode("utf-8"))
edit("SFW/Updates/UpdateInfo.cs", [
    ("https://api.github.com/repos/SagerNet/sing-box/releases", f"https://api.github.com/repos/{repo}/releases"),
    ('"?per_page=3"', '"?per_page=30"'),
    ('$"SFW-{version}-{Architecture}.exe"', '"SFW_windows_" + (Architecture == "x64" ? "amd64" : Architecture) + ".exe"'),
    ("Path.GetFileName(new Uri(DownloadURL).AbsolutePath)", '"SFW-" + VersionName + ".exe"'),
])
edit("SFW/Settings/SettingsPage.xaml.cs", [
    ("https://github.com/SagerNet/sing-box/releases", f"https://github.com/{repo}/releases"),
])
PY
echo "windows-update: update check → https://github.com/$repo/releases"

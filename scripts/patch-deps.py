#!/usr/bin/env python3
"""Patch Go dependencies of the assembled tree.

usage: scripts/patch-deps.py OUT_DIR PATCH_ROOT

PATCH_ROOT/<module path>/*.patch (e.g. patches/deps/github.com/sagernet/quic-go/)
holds the patches for one module, applied in name order. For each module:
the version OUT_DIR/go.mod requires is downloaded from the module proxy as Go
would, checked against its go.sum hash, unpacked into
OUT_DIR/third_party/<module path>, patched there, and go.mod gets
`replace <module> => ./third_party/<module>`.

Needs no Go toolchain (prepare.sh runs before setup-go). A patch that does not
apply fails the run: the dependency changed the lines it touches; if the new
version fixes the problem, delete the patch. Prints one line per patched
module: <module>@<version>.
"""
import base64
import hashlib
import io
import os
import re
import subprocess
import sys
import urllib.request
import zipfile


def die(message):
    sys.exit(f"patch-deps: {message}")


def escape(path):
    # Module proxy case encoding: an upper-case letter becomes "!" + lower case.
    return re.sub(r"[A-Z]", lambda m: "!" + m.group(0).lower(), path)


def proxy():
    for entry in re.split(r"[,|]", os.environ.get("GOPROXY", "")):
        if entry.startswith(("https://", "http://")):
            return entry.rstrip("/")
    return "https://proxy.golang.org"


def required_version(go_mod, module):
    found = re.findall(r"^\s*(?:require\s+)?" + re.escape(module) + r"\s+(v\S+)", go_mod, re.M)
    if len(set(found)) != 1:
        die(f"{module}: expected one required version in go.mod, found {found or 'none'}")
    return found[0]


def hash1(archive):
    # golang.org/x/mod/sumdb/dirhash.Hash1 over the module zip, as go.sum records it.
    lines = []
    for name in sorted(n for n in archive.namelist() if not n.endswith("/")):
        if "\n" in name:
            die(f"file name with a newline in the module zip: {name!r}")
        lines.append(f"{hashlib.sha256(archive.read(name)).hexdigest()}  {name}\n")
    return "h1:" + base64.b64encode(hashlib.sha256("".join(lines).encode()).digest()).decode()


def main():
    if len(sys.argv) != 3:
        die("usage: patch-deps.py OUT_DIR PATCH_ROOT")
    out, root = sys.argv[1], sys.argv[2]
    modules = sorted(
        os.path.relpath(d, root)
        for d, _, files in os.walk(root)
        if any(f.endswith(".patch") for f in files)
    )
    if not modules:
        return
    go_mod_path = os.path.join(out, "go.mod")
    with open(go_mod_path, encoding="utf-8") as f:
        go_mod = f.read()
    with open(os.path.join(out, "go.sum"), encoding="utf-8") as f:
        go_sum = f.read()
    replaces = []
    for module in modules:
        module = module.replace(os.sep, "/")
        if re.search(r"^\s*(?:replace\s+)?" + re.escape(module) + r"(\s+v\S+)?\s+=>", go_mod, re.M):
            die(f"{module}: go.mod already replaces it")
        version = required_version(go_mod, module)
        want = re.findall(r"^" + re.escape(module) + r" " + re.escape(version) + r" (h1:\S+)$", go_sum, re.M)
        if len(want) != 1:
            die(f"{module}@{version}: no go.sum hash for the module zip")
        url = f"{proxy()}/{escape(module)}/@v/{escape(version)}.zip"
        data = None
        for attempt in range(3):
            try:
                with urllib.request.urlopen(url, timeout=60) as response:
                    data = response.read()
                break
            except OSError as err:
                if attempt == 2:
                    die(f"download {url}: {err}")
        archive = zipfile.ZipFile(io.BytesIO(data))
        got = hash1(archive)
        if got != want[0]:
            die(f"{module}@{version}: zip hash {got}, go.sum has {want[0]}")
        rel = f"third_party/{module}"
        dest = os.path.join(out, rel)
        if os.path.exists(dest):
            die(f"{dest} already exists")
        prefix = f"{module}@{version}/"
        for info in archive.infolist():
            if info.is_dir():
                continue
            if not info.filename.startswith(prefix) or ".." in info.filename.split("/"):
                die(f"unexpected path in the module zip: {info.filename}")
            target = os.path.join(dest, info.filename[len(prefix):])
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with open(target, "wb") as f:
                f.write(archive.read(info))
        patch_dir = os.path.join(root, module)
        for name in sorted(n for n in os.listdir(patch_dir) if n.endswith(".patch")):
            patch = os.path.abspath(os.path.join(patch_dir, name))
            result = subprocess.run(
                ["git", "apply", "--directory", rel, patch], cwd=out, capture_output=True, text=True
            )
            if result.returncode != 0:
                sys.stderr.write(result.stderr)
                die(
                    f"{module}@{version}: {name} does not apply. The dependency changed these lines; "
                    "if this version fixes the problem, delete the patch, otherwise regenerate it."
                )
        replaces.append(f"replace {module} => ./{rel}\n")
        print(f"{module}@{version}")
    if not go_mod.endswith("\n"):
        go_mod += "\n"
    go_mod += "\n// ut: patched dependencies (scripts/patch-deps.py, patches/deps/)\n" + "".join(replaces)
    with open(go_mod_path, "w", encoding="utf-8") as f:
        f.write(go_mod)


if __name__ == "__main__":
    main()

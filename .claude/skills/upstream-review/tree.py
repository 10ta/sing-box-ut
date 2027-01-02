#!/usr/bin/env python3
"""Keep the Hachimi development tree in step with the repository. Standard library only, no network but `git ls-remote`.

  tree.py index                  rebuild index.md and the generated part of README.md
  tree.py check [--repo DIR]     what is wrong, missing or behind; exit 1 if anything is
  tree.py synced [--repo DIR]    say that origin/main is recorded up to its head (after recording it)
  tree.py archive                move what was finished in an earlier month to archive/YYYY-MM/
  tree.py self-test              try all of the above on a made-up tree

The tree is a private directory outside this repository: $UT_TREE, or --tree DIR.
"""
import argparse
import collections
import datetime
import glob
import os
import re
import subprocess
import sys
import tempfile

STAGES = "想法 取证 设计 实现 CI 合并 发布 服务器 客户端 真机确认".split()
RESULTS = "未判 有效 无效 被取代 搁置".split()  # 另有「并入 <节点>」
CHECKS = "未量 部分 达标 未达标 作废".split()
FIELDS = "id title goal priority stage result updated children notes summary waits next".split()
NEEDED = "id title goal priority stage result updated summary".split()
CHECK_FIELDS = "节点 状态 谁 优先 加入 要确认 怎么量 达标→没达标".split()
ID = r"[A-Z]\d*[a-z]?"
LINK = re.compile(r"(?<=\]\()(?!https?:|#)([^)#\s]+)")
BEGIN, END = "<!-- 以下由 tree.py index 生成 -->", "<!-- 生成到此为止 -->"
HOME_LINES = 150
STALE_DAYS = 14

Node = collections.namedtuple("Node", "path meta body")
Check = collections.namedtuple("Check", "id path meta")


def read(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


def write(path, text):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    with open(path + ".tmp", "w", encoding="utf-8") as f:
        f.write(text)
    os.replace(path + ".tmp", path)


def listed(text):
    return [x for x in re.split(r"[、,，\s]+", text or "") if x]


def parse_node(path):
    m = re.match(r"---\n(.*?)\n---\n(.*)", read(path), re.S)
    if not m:
        return Node(path, {}, read(path))
    return Node(path, dict((k.strip(), v.strip()) for k, _, v in (l.partition(":") for l in m[1].split("\n"))), m[2])


def parse_checks(text, path=""):
    out = []
    for part in re.split(r"(?m)^(?=## V\d+\b)", text)[1:]:
        meta = {m[1]: m[2].strip() for m in re.finditer(r"(?m)^- ([^：\n]{1,10})：(.*)$", part)}
        out.append(Check(re.match(r"## (V\d+)", part)[1], path, meta))
    return out


class Tree:
    def __init__(self, root):
        self.root = root
        self.nodes = [parse_node(p) for p in self.files("nodes/*.md") + self.files("archive/*/nodes/*.md")]
        self.checks = [c for p in self.files("checks*.md") + self.files("archive/*/checks.md") for c in parse_checks(read(p), p)]

    def files(self, pattern):
        return sorted(glob.glob(os.path.join(self.root, pattern)))

    def path(self, *name):
        return os.path.join(self.root, *name)

    def rel(self, path):
        return os.path.relpath(path, self.root)

    def versions(self):
        """The last row of each target and component; a target column may name several."""
        last = collections.OrderedDict()
        for row in read(self.path("deployments.tsv")).splitlines()[1:]:
            when, _, targets, what, version, note = (row.split("\t") + [""] * 6)[:6]
            if what in ("sing-box", "客户端", "Mimic") and version and "**失败**" not in note:
                for target in targets.split():
                    last[target, what] = (when, version)
        return last


def order(name):
    m = re.match(r"([A-Z]+)(\d*)(.*)", name)
    return (m[1], int(m[2] or 0), m[3]) if m else (name, 0, "")


def open_node(meta):
    return meta.get("result") == "未判"


def open_check(meta):
    return meta.get("状态") in ("未量", "部分")


def cell(text):
    return (text or "").replace("|", "\\|")


def index(tree):
    by_node = collections.defaultdict(list)
    for c in tree.checks:
        for n in listed(c.meta.get("节点")):
            by_node[n].append(c)
    link = lambda n: f"[{n.meta['id']}]({tree.rel(n.path)})"
    nodes = sorted(tree.nodes, key=lambda n: order(n.meta.get("id", "")))
    active, done = [n for n in nodes if open_node(n.meta)], [n for n in nodes if not open_node(n.meta)]
    out = ["# 索引", "", "由 `tree.py index` 生成，不要手改。改节点开头的字段，再生成。", "",
           f"没结束的节点 {len(active)} 个，已结束 {len(done)} 个；没量完的验证 {sum(open_check(c.meta) for c in tree.checks)} 条，"
           f"已判 {sum(not open_check(c.meta) for c in tree.checks)} 条。", "", "## 没结束的节点", "",
           "阶段：" + " → ".join(STAGES) + "。写的是已经到了哪一步。", ""]
    for priority in sorted({n.meta.get("priority", "") for n in active}):
        out += [f"### {priority}", "", "| 节点 | 现在的结论 | 阶段 | 在等 | 下一步、验证 |", "|---|---|---|---|---|"]
        for n in active:
            m = n.meta
            if m.get("priority", "") != priority:
                continue
            kids = listed(m.get("children"))
            checks = sorted({c.id for k in [m["id"], *kids] for c in by_node[k] if open_check(c.meta)}, key=lambda v: int(v[1:]))
            todo = m.get("next", "")
            extra = [v for v in checks if not re.search(rf"{v}\b", todo)]
            out.append("| " + " | ".join(cell(x) for x in (f"{link(n)} {m.get('title', '')}", m.get("summary"), m.get("stage"),
                                                         m.get("waits"), "；".join(x for x in (todo, "、".join(extra)) if x))) + " |")
        out.append("")
    out += ["## 已结束的节点", "", "| 节点 | 结果 | 结论 | 更新 |", "|---|---|---|---|"]
    out += ["| " + " | ".join(cell(x) for x in (f"{link(n)} {n.meta.get('title', '')}", n.meta.get("result"), n.meta.get("summary"), n.meta.get("updated"))) + " |" for n in done]
    checks = sorted(tree.checks, key=lambda c: (c.meta.get("优先", ""), int(c.id[1:])))
    out += ["", "## 没量完的验证", "", "| 编号 | 节点 | 要确认 | 谁 | 优先 | 状态 |", "|---|---|---|---|---|---|"]
    short = lambda text: text if len(text) <= 90 else text[:88] + "……"
    out += [f"| [{c.id}]({tree.rel(c.path)}) | {c.meta.get('节点', '')} | {cell(short(c.meta.get('要确认', '')))} | {c.meta.get('谁', '')} | {c.meta.get('优先', '')} | {c.meta.get('状态', '')} |"
            for c in checks if open_check(c.meta)]
    out += ["", "## 已判的验证", "", "永远保留。", "", "| 编号 | 节点 | 要确认 | 结果 | 判定日期 |", "|---|---|---|---|---|"]
    out += [f"| [{c.id}]({tree.rel(c.path)}) | {c.meta.get('节点', '')} | {cell(short(c.meta.get('要确认', '')))} | {cell(c.meta.get('状态', ''))} | {c.meta.get('判定', '')} |"
            for c in sorted(checks, key=lambda c: int(c.id[1:])) if not open_check(c.meta)]
    write(tree.path("index.md"), "\n".join(out) + "\n")

    home = read(tree.path("README.md"))
    block = [BEGIN, "", "| 哪里 | 什么 | 版本 | 从何时（北京） |", "|---|---|---|---|"]
    block += [f"| {t} | {w} | {cell(v)} | {at} |" for (t, w), (at, v) in tree.versions().items()] + ["", END]
    write(tree.path("README.md"), re.sub(re.escape(BEGIN) + ".*?" + re.escape(END), lambda _: "\n".join(block), home, flags=re.S))


def git(where, *args):
    r = subprocess.run(["git", "-C", where, *args], capture_output=True, text=True)
    return r.stdout if r.returncode == 0 else None


def check(tree, repo=None, today=None):
    bad = []
    say = bad.append
    today = today or datetime.date.today()
    ids = {}
    for n in tree.nodes:
        name, m = tree.rel(n.path), n.meta
        for f in NEEDED:
            if not m.get(f):
                say(f"{name}: 缺字段 {f}")
        for f in m:
            if f not in FIELDS:
                say(f"{name}: 不认识的字段 {f}")
        if m.get("stage") not in STAGES:
            say(f"{name}: 阶段写错：{m.get('stage')}")
        if m.get("result") not in RESULTS and not re.fullmatch(rf"并入 {ID}", m.get("result", "")):
            say(f"{name}: 结果写错：{m.get('result')}")
        for i in [m.get("id", ""), *listed(m.get("children"))]:
            if i in ids:
                say(f"{name}: 编号 {i} 和 {ids[i]} 重复")
            ids[i] = name
    seen = {}
    for c in tree.checks:
        if c.id in seen:
            say(f"{tree.rel(c.path)}: {c.id} 和 {seen[c.id]} 重复")
        seen[c.id] = tree.rel(c.path)
        for f in CHECK_FIELDS + ([] if open_check(c.meta) else ["判定", "结果"]):
            if not c.meta.get(f):
                say(f"{c.id}: 缺「{f}」")
        if c.meta.get("状态") not in CHECKS:
            say(f"{c.id}: 状态写错：{c.meta.get('状态')}")
        for n in listed(c.meta.get("节点")):
            if n not in ids:
                say(f"{c.id}: 没有节点 {n}")
        if open_check(c.meta) and "archive" in tree.rel(c.path):
            say(f"{c.id}: 没量完却在存档里")
    watched = {n for c in tree.checks if open_check(c.meta) for n in listed(c.meta.get("节点"))}
    for n in tree.nodes:
        m = n.meta
        mine = {m.get("id"), *listed(m.get("children"))}
        if m.get("result") == "有效" and mine & watched:
            say(f"{m['id']}: 判了有效，还有没量完的验证")
        if open_node(m) and m.get("stage") in STAGES[STAGES.index("合并"):] and not mine & watched and not re.search(rf"\b{ID}\b", m.get("next", "")):
            say(f"{m['id']}: 已经{m['stage']}，没有验证点也没有指向别的节点")
        if open_node(m) and not (m.get("waits") or m.get("next")):
            say(f"{m['id']}: 没结束，却没写在等谁、下一步做什么")
        for v in re.findall(r"\bV\d+\b", m.get("next", "")):
            if v not in seen:
                say(f"{m['id']}: 没有 {v}")
        into = re.fullmatch(rf"并入 ({ID})", m.get("result", ""))
        if into and into[1] not in ids:
            say(f"{m['id']}: 没有节点 {into[1]}")
    for path in tree.files("*.md") + tree.files("history/*.md") + [n.path for n in tree.nodes]:
        for target in LINK.findall(read(path)):
            if not os.path.exists(os.path.join(os.path.dirname(path), target)):
                say(f"{tree.rel(path)}: 链接断了：{target}")
    home = read(tree.path("README.md"))
    if home.count("\n") > HOME_LINES:
        say(f"README.md 超过 {HOME_LINES} 行，挪一些到节点里")
    m = re.search(r"更新：(\d{4}-\d\d-\d\d)", home)
    newest = max((n.meta.get("updated", "") for n in tree.nodes), default="")
    if not m:
        say("README.md 没写「更新：日期」")
    elif m[1] < newest:
        say(f"README.md 更新于 {m[1]}，节点已经改到 {newest}：「现在」一节可能过时")
    for n in tree.nodes:
        try:
            age = (today - datetime.date.fromisoformat(n.meta.get("updated", ""))).days
        except ValueError:
            say(f"{n.meta.get('id')}: updated 不是日期")
            continue
        if open_node(n.meta) and n.meta.get("priority") in ("P0", "P1") and age > STALE_DAYS:
            say(f"{n.meta['id']}: {n.meta['priority']}，{age} 天没更新")
    bad += lost(tree)
    if repo:
        bad += behind(tree, repo, home)
    return bad


def lost(tree):
    """Nothing that was committed may disappear: nodes, checks, rows of the history and of the deployments."""
    if git(tree.root, "rev-parse", "--verify", "-q", "HEAD") is None:
        return []
    names = (git(tree.root, "ls-tree", "-r", "--name-only", "HEAD", ".") or "").split("\n")
    old = lambda name: git(tree.root, "show", "HEAD:./" + name) or ""
    out, now_ids, now_checks = [], {n.meta.get("id") for n in tree.nodes}, {c.id: c for c in tree.checks}
    for name in names:
        if re.search(r"(^|/)nodes/[^/]+\.md$", name):
            m = re.search(r"(?m)^id: *(\S+)", old(name))
            if m and m[1] not in now_ids:
                out.append(f"节点 {m[1]} 不见了：结束的节点改状态，不删")
        elif re.search(r"(^|/)checks[^/]*\.md$", name):
            for c in parse_checks(old(name)):
                if c.id not in now_checks:
                    out.append(f"{c.id} 不见了：量完的验证改状态，不删")
                elif not open_check(c.meta) and c.meta.get("结果", "") not in now_checks[c.id].meta.get("结果", ""):
                    out.append(f"{c.id} 已判的结果被改掉了：旧结果留着，在后面补")
        elif name.startswith("history/") or name in ("deployments.tsv", "measurements/speedtests.csv"):
            new = set(read(tree.path(name)).splitlines()) if os.path.exists(tree.path(name)) else set()
            gone = [l for l in old(name).splitlines() if l.strip() and l not in new]
            if gone and not (name.endswith(".csv") and gone == [old(name).splitlines()[0]]):
                out.append(f"{name}: 少了 {len(gone)} 行，只能追加：{gone[0][:60]}")
    return out


def behind(tree, repo, home):
    """What the repository has and the tree does not say."""
    out = []
    remote = git(repo, "ls-remote", "origin", "refs/heads/*", "refs/tags/v*")
    if remote is None:
        return [f"读不到 {repo} 的 origin，没有核对仓库"]
    refs = dict(reversed(l.split("\t")) for l in remote.splitlines())
    head = refs.get("refs/heads/main", "")
    synced = re.search(r"已记到 main：`([0-9a-f]{7,40})`", home)
    if not synced:
        out.append("README.md 没写「已记到 main：`提交`」")
    elif not head.startswith(synced[1]):
        new = git(repo, "log", "--format=%h %s", f"{synced[1]}..{head}")
        out.append("main 有没记进树的提交：" + ("；".join(new.splitlines()[:12]) if new else f"{synced[1]} → {head[:7]}（先 git fetch origin main）"))
    text = "\n".join(read(p) for p in tree.files("*.md") + tree.files("nodes/*.md") + tree.files("history/*.md") + tree.files("archive/**/*.md") + tree.files("archive/*/nodes/*.md"))
    for ref in sorted(refs):
        name = ref.removeprefix("refs/heads/")
        if ref.startswith("refs/heads/test/") and not re.search(re.escape(name) + r"(?![\w-])", text):
            out.append(f"分支 {name} 没有出现在树里：记到它的节点，或确认没用后由用户删")
    titles = re.findall(r"(?m)^- \[ \] (?:\*\*(.+?)\*\*|([^：]+))：", git(repo, "show", f"{head}:protocol/NOTES.md") or "")
    have = {x.replace("`", "").strip() for n in tree.nodes for x in re.split(r"[,，、]", n.meta.get("notes", ""))}
    for a, b in titles:
        title = re.sub(r"`download`|（.*?）", "", a or b).replace("`", "").strip()
        if not any(x and (x in title or title in x) for x in have):
            out.append(f"NOTES.md 的「{a or b}」在树里没有节点（节点的 notes 字段）")
    return out


def synced(tree, repo):
    head = (git(repo, "ls-remote", "origin", "refs/heads/main") or "").split("\t")[0]
    if not head:
        sys.exit(f"读不到 {repo} 的 origin")
    home = read(tree.path("README.md"))
    new, n = re.subn(r"已记到 main：`[0-9a-f]+`", f"已记到 main：`{head[:7]}`", home)
    if not n:
        sys.exit("README.md 没写「已记到 main：`提交`」")
    write(tree.path("README.md"), new)
    print(head[:7])


def moved_text(text, old, new):
    """Relative links of a file that moves from one path to another."""
    at = lambda m: os.path.relpath(os.path.normpath(os.path.join(os.path.dirname(old), m[1])), os.path.dirname(new))
    return LINK.sub(at, text)


def archive(tree, today=None):
    """Finished nodes and judged checks of earlier months go to archive/YYYY-MM/. Nothing is deleted."""
    month = f"{today or datetime.date.today():%Y-%m}"
    for n in tree.nodes:
        done = n.meta.get("updated", "")[:7]
        if "archive" in tree.rel(n.path) or open_node(n.meta) or not done or done >= month:
            continue
        target = tree.path("archive", done, "nodes", os.path.basename(n.path))
        write(target, moved_text(read(n.path), n.path, target))
        os.remove(n.path)
        print(f"{n.meta['id']} → {tree.rel(target)}")
    path = tree.path("checks.md")
    parts = re.split(r"(?m)^(?=## V\d+\b)", read(path))
    keep, moved = [parts[0]], collections.defaultdict(list)
    for part in parts[1:]:
        c = parse_checks(part)[0]
        done = c.meta.get("判定", "")[:7]
        part = part.rstrip() + "\n\n"
        if not open_check(c.meta) and done and done < month:
            moved[done].append(moved_text(part, path, tree.path("archive", done, "checks.md")))
        else:
            keep.append(part)
    for done, some in moved.items():
        target = tree.path("archive", done, "checks.md")
        old = read(target) if os.path.exists(target) else f"# {done} 判完的验证\n\n永远保留。\n\n"
        write(target, old.rstrip() + "\n\n" + "".join(some).rstrip() + "\n")
        print(f"{len(some)} 条验证 → {tree.rel(target)}")
    write(path, "".join(keep).rstrip() + "\n")


def self_test():
    node = "---\nid: {0}\ntitle: 题\ngoal: 快\npriority: P1\nstage: {1}\nresult: {2}\nupdated: {3}\nsummary: 结论\nwaits: 用户\nnext: {4}\n---\n\n# {0}\n"
    v = "## {0} · {1}\n\n- 节点：{1}\n- 状态：{2}\n- 谁：agent\n- 优先：P1\n- 加入：2026-12-30\n- 要确认：甲\n- 怎么量：乙\n- 达标→没达标：丙\n{3}\n"
    day = datetime.date(2027, 1, 2)
    with tempfile.TemporaryDirectory() as d:
        put = lambda name, text: write(os.path.join(d, name), text)
        put("README.md", f"# 树\n\n更新：2027-01-02\n\n已记到 main：`1234567`\n\n{BEGIN}\n{END}\n")
        put("nodes/A1.md", node.format("A1", "客户端", "未判", "2027-01-02", "V1"))
        put("nodes/A2.md", node.format("A2", "真机确认", "有效", "2026-12-20", "") + "[表](../checks.md)\n")
        put("checks.md", "# 验证\n\n" + v.format("V1", "A1", "未量", "") + "\n" + v.format("V2", "A2", "达标", "- 判定：2026-12-30\n- 结果：14%\n"))
        put("history/2026-12.md", "| 12-20 | 甲 |\n")
        put("deployments.tsv", "h\n2027-01-01\t日\tA B\tsing-box\tut.1\t\n2027-01-02\t日\tA\tsing-box\tut.2\t\n2027-01-02\t日\tB\tsing-box\tut.3\t**失败**\n")
        put("measurements/speedtests.csv", "time\n1\n")
        t = lambda: Tree(d)
        index(t())
        assert check(t(), today=day) == [], check(t(), today=day)
        home = read(os.path.join(d, "README.md"))
        assert "| A | sing-box | ut.2 |" in home and "| B | sing-box | ut.1 |" in home
        git(d, "init", "-q"), git(d, "add", "-A")
        assert git(d, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-qm", "t") is not None

        def found(name, text, word):
            old = read(os.path.join(d, name))
            put(name, text)
            bad = check(t(), today=day)
            assert any(word in b for b in bad), (word, bad)
            put(name, old)

        checks = read(os.path.join(d, "checks.md"))
        found("checks.md", checks[:checks.index("## V2")], "V2 不见了")
        found("checks.md", checks.replace("14%", "9%"), "V2 已判的结果被改掉了")
        found("checks.md", checks.replace("状态：达标", "状态：未量"), "A2: 判了有效")
        found("checks.md", checks.replace("节点：A1", "节点：B7"), "没有节点 B7")
        found("history/2026-12.md", "", "只能追加")
        found("nodes/A1.md", node.format("A1", "上线", "未判", "2027-01-02", "V1"), "阶段写错")
        found("nodes/A1.md", node.format("A3", "客户端", "未判", "2027-01-02", "V1"), "节点 A1 不见了")
        found("nodes/A1.md", node.format("A1", "客户端", "未判", "2026-12-01", "V1"), "天没更新")
        found("nodes/A2.md", read(os.path.join(d, "nodes/A2.md")).replace("../checks", "checks"), "链接断了")
        found("README.md", home.replace("2027-01-02\n", "2026-12-30\n"), "可能过时")
        archive(t(), day)
        index(t())
        assert os.path.exists(os.path.join(d, "archive/2026-12/nodes/A2.md")) and "V2" in read(os.path.join(d, "archive/2026-12/checks.md"))
        assert "(../../../checks.md)" in read(os.path.join(d, "archive/2026-12/nodes/A2.md"))
        assert check(t(), today=day) == [], check(t(), today=day)
    print("self-test ok")


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("what", choices="index check synced archive self-test".split())
    p.add_argument("--tree", default=os.environ.get("UT_TREE"))
    p.add_argument("--repo")
    a = p.parse_args()
    if a.what == "self-test":
        return self_test()
    if not a.tree or not os.path.isdir(a.tree):
        sys.exit("set UT_TREE, or --tree, to the directory of the tree")
    tree = Tree(a.tree)
    if a.what == "index":
        index(tree)
    elif a.what == "archive":
        archive(tree)
        index(Tree(a.tree))
    elif a.what == "synced":
        synced(tree, a.repo or ".")
    else:
        bad = check(tree, a.repo)
        print("\n".join(bad) or "ok")
        sys.exit(bool(bad))


if __name__ == "__main__":
    main()

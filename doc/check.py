#!/usr/bin/env python3
"""离线检查工程文档的链接、标题锚点、事项结构和归档清单。"""

import hashlib
import json
import re
from pathlib import Path
from urllib.parse import unquote

ROOT = Path(__file__).resolve().parent.parent
FENCE = re.compile(r"^\s*(`{3,}|~{3,})")
INLINE = re.compile(r"(`+)(.*?)\1")
LINK = re.compile(r"!?\[[^\]]*\]\(([^)\n]+)\)")
LABELED_LINK = re.compile(r"(?<!!)\[([^\]]*)\]\(([^)\n]+)\)")
HEADING = re.compile(r"^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$")
URL = re.compile(r"^[a-zA-Z][\w+.-]*:")
SHA256 = re.compile(r"^[0-9a-f]{64}$")
STATUS_LINE = re.compile(r"^\s*-\s*(状态|实现|评审|验证)\s*[：:]")
ISSUE_FIELDS = (
    (
        "状态",
        {
            "Idea",
            "Proposed",
            "Accepted",
            "Implementing",
            "Reviewing",
            "Validating",
            "Done",
            "Blocked",
            "Deferred",
            "Rejected",
            "Superseded",
        },
    ),
    ("实现", {"未开始", "进行中", "部分完成", "已完成", "不适用"}),
    ("评审", {"待评审", "有遗留", "已通过", "不适用"}),
    ("验证", {"待验证", "部分通过", "未通过", "已通过", "不适用"}),
)
TOPICS = {
    "issues": ("KIBI", None),
    "adr": ("ADR", {"提议", "已采纳", "已否决", "已替代"}),
    "specs": ("SPEC", {"草案", "冻结", "已替代"}),
}
ARCHIVED_STATUSES = {"Done", "Rejected", "Superseded"}
STAGE5 = "KibiKV-Core-v4.1-stage5-67a224eb.md"
MANIFEST_ITEMS = 30
MATERIAL_FILES = 25


def show(root, path):
    try:
        return path.resolve().relative_to(root.resolve()).as_posix()
    except ValueError:
        return str(path)


def visible_lines(text, strip_code=True):
    fence = None
    for number, line in enumerate(text.splitlines(), 1):
        marker = FENCE.match(line)
        if fence is None and marker:
            fence = marker.group(1)
        elif fence is not None:
            fence = None if line.strip().startswith(fence) else fence
        else:
            yield number, INLINE.sub("", line) if strip_code else line


def github_slug(text):
    for pattern, repl in (
        (r"(`+)(.*?)\1", r"\2"),
        (r"!?\[([^\]]*)\]\([^)]*\)", r"\1"),
        (r"<[^>]+>", ""),
        (r"(?<!\w)_([^_]+)_(?!\w)", r"\1"),
        (r"[*~]", ""),
    ):
        text = re.sub(pattern, repl, text)
    text = text.strip().lower()
    return "".join(c for c in text if c.isalnum() or c in "-_ ").replace(" ", "-")


def anchors(text):
    """按 GitHub 规则生成标题锚点，重复标题依次追加 -1、-2。"""
    seen, counts = set(), {}
    for _, line in visible_lines(text, strip_code=False):
        if match := HEADING.match(line):
            base = github_slug(match.group(2))
            slug = base if (count := counts.get(base, 0)) == 0 else f"{base}-{count}"
            while slug in seen:
                count += 1
                slug = f"{base}-{count}"
            counts[base] = count + 1
            seen.add(slug)
    return seen


def local_path(target):
    path = unquote(target.partition("#")[0].split("?", 1)[0])
    return path if path and not URL.match(path) and not path.startswith("//") else ""


def link_value(raw):
    raw = raw.strip()
    if raw.startswith("<") and ">" in raw:
        return raw[1 : raw.index(">")].strip()
    return re.split(r"\s+[\"']", raw, maxsplit=1)[0].strip()


def link_targets(text):
    for number, line in visible_lines(text):
        for match in LINK.finditer(line):
            yield number, link_value(match.group(1))


def labeled_link_targets(text):
    for number, line in visible_lines(text):
        for match in LABELED_LINK.finditer(line):
            yield number, match.group(1).strip(), link_value(match.group(2))


def linked_paths(readme):
    return {
        (readme.parent / path).resolve()
        for _, target in link_targets(readme.read_text(encoding="utf-8"))
        if (path := local_path(target))
    }


def scanned_files(root):
    doc = root / "doc"
    files = [root / "AGENTS.md", *root.glob("README*.md"), *doc.rglob("*.md")]
    index = doc / "README.md"
    if index.is_file():
        for _, target in link_targets(index.read_text(encoding="utf-8")):
            if (path := local_path(target)) and not path.startswith("/"):
                linked = (doc / path).resolve()
                if linked.is_file() and linked.name.startswith("README"):
                    files.append(linked)
    return sorted({path.resolve() for path in files if path.is_file()})


def outside(root, path):
    try:
        path.resolve().relative_to(root.resolve())
        return False
    except ValueError:
        return True


def check_links(root):
    errors = []
    for source in scanned_files(root):
        for number, target in link_targets(source.read_text(encoding="utf-8")):
            if not target or target.startswith("//"):
                continue
            if URL.match(target):
                if target.lower().startswith("file:"):
                    errors.append(f"{show(root, source)}:{number} 链接不能使用本地文件协议：{target}")
                elif re.match(r"^[A-Za-z]:[\\/]", target):
                    errors.append(f"{show(root, source)}:{number} 链接不能使用绝对路径：{target}")
                continue
            raw_path, _, fragment = target.partition("#")
            path = unquote(raw_path.split("?", 1)[0])
            site_index = source.resolve() == (root / "site/README.md").resolve()
            if path.startswith("/") and not (site_index and path.startswith("/docs/")):
                errors.append(f"{show(root, source)}:{number} 链接不能使用绝对路径：{target}")
                continue
            if not path:
                resolved = source
            elif site_index and path.startswith("/docs/"):
                base = root / "site/content/docs" / path[len("/docs/") :].strip("/")
                options = (base / "_index.md", base / "index.md", base.with_suffix(".md"), base)
                resolved = next((p for p in options if p.exists()), base)
            else:
                resolved = (source.parent / path).resolve()
            if outside(root, resolved):
                errors.append(f"{show(root, source)}:{number} 链接越出仓库：{target}")
                continue
            if not resolved.exists():
                errors.append(f"{show(root, source)}:{number} 链接目标不存在：{target}")
            elif (
                fragment
                and not re.fullmatch(r"L\d+(?:-L?\d+)?", fragment)
                and resolved.is_file()
                and resolved.suffix == ".md"
                and unquote(fragment) not in anchors(resolved.read_text(encoding="utf-8"))
            ):
                errors.append(f"{show(root, source)}:{number} 标题锚点不存在：{target}")
    return errors


def section_body(text, name):
    """返回指定二级标题的小节正文，不把代码围栏内的标题当作小节边界。"""
    lines, start, fence = text.splitlines(), None, None
    for index, line in enumerate(lines):
        marker = FENCE.match(line)
        if fence is None and marker:
            fence = marker.group(1)
            continue
        if fence is not None:
            if line.strip().startswith(fence):
                fence = None
            continue
        if start is None:
            if re.fullmatch(rf"## {re.escape(name)}[ \t]*", line):
                start = index + 1
        elif re.match(r"^#{1,2} ", line):
            return "\n".join(lines[start:index])
    return "\n".join(lines[start:]) if start is not None else None


def check_issue(rel, lines, text, errors):
    if len(lines) < 6 or lines[1].strip() != "":
        errors.append(f"{rel}:2 标题后应空一行再写四行状态")
    values, valid = {}, True
    for index, (field, allowed) in enumerate(ISSUE_FIELDS):
        line_no = 3 + index
        match = re.fullmatch(rf"- {field}：(\S+)", lines[line_no - 1]) if len(lines) >= line_no else None
        value = match.group(1) if match else None
        if value not in allowed:
            reason = f"应独立为「- {field}：<值>」" if match is None else f"{field}取值无效：{value}"
            errors.append(f"{rel}:{line_no} {reason}")
            valid = False
        values[field] = value
    for name in ("验收标准", "证据", "下一步"):
        if not (section_body(text, name) or "").strip():
            errors.append(f"{rel} ## {name} 缺少或为空")
    h1_lines = [
        number
        for number, line in visible_lines(text, strip_code=False)
        if (match := HEADING.match(line)) and match.group(1) == "#"
    ]
    if h1_lines != [1]:
        errors.append(f"{rel} 应只有一个一级标题且位于第 1 行")
    seen = {}
    for number, line in visible_lines(text):
        if match := STATUS_LINE.match(line):
            field = match.group(1)
            if field in seen:
                errors.append(f"{rel}:{number} 状态行重复：{field}（首次在第 {seen[field]} 行）")
            else:
                seen[field] = number
                if not 3 <= number <= 6:
                    errors.append(f"{rel}:{number} 状态行不能出现在四行头部之外：{field}")
    if valid and values["状态"] == "Done":
        if (
            values["实现"] != "已完成"
            or values["评审"] not in ("已通过", "不适用")
            or values["验证"] not in ("已通过", "不适用")
        ):
            errors.append(f"{rel} 标为 Done 但实现/评审/验证未齐备")
        if not any(LINK.search(line) for _, line in visible_lines(section_body(text, "证据") or "")):
            errors.append(f"{rel} ## 证据 缺少签收链接（Done）")
    return values["状态"] if values["状态"] in ISSUE_FIELDS[0][1] else None


def check_issue_index(root, readme, issues, errors):
    readme_rel, text = show(root, readme), readme.read_text(encoding="utf-8")
    seen_targets, seen_labels = {}, {}
    for group in ("在办", "归档"):
        body = section_body(text, group)
        if body is None:
            errors.append(f"{readme_rel} 缺少 ## {group} 分组")
            continue
        for _, label, target in labeled_link_targets(body):
            if not (path := local_path(target)):
                errors.append(f"{readme_rel} ## {group} 链接应指向本目录 Issue：{target}")
                continue
            resolved = (readme.parent / path).resolve()
            if resolved in seen_targets:
                errors.append(f"{show(root, resolved)} 在 {readme_rel} 中重复登记")
                continue
            seen_targets[resolved] = (group, label)
            match = re.fullmatch(r"KIBI-(\d{4})", label)
            if not match:
                errors.append(f"{readme_rel} ## {group} 链接标注应为 KIBI-xxxx：{label or target}")
            if resolved not in issues:
                errors.append(f"{readme_rel} ## {group} 链接指向未知 Issue：{target}")
                continue
            rel, number, status = issues[resolved]
            if match and match.group(1) != number:
                errors.append(f"{rel} 在 {readme_rel} 的标注 {label} 与编号 {number} 不一致")
            if match:
                if label in seen_labels and seen_labels[label] != resolved:
                    errors.append(f"{readme_rel} 标注 {label} 指向多个 Issue")
                seen_labels.setdefault(label, resolved)
            expected = "归档" if status in ARCHIVED_STATUSES else "在办"
            if status is not None and group != expected:
                errors.append(f"{rel} 状态 {status} 应登记在 {readme_rel} 的 ## {expected} 分组")
    for resolved, (rel, _, _) in sorted(issues.items()):
        if resolved not in seen_targets:
            errors.append(f"{rel} 未在 {readme_rel} 中登记链接")


def check_topics(root):
    errors = []
    for sub, (prefix, statuses) in TOPICS.items():
        folder, readme = root / "doc" / sub, root / "doc" / sub / "README.md"
        if not folder.is_dir():
            errors.append(f"{show(root, folder)} 目录不存在")
            continue
        if not readme.is_file():
            errors.append(f"{show(root, readme)} 缺少目录索引")
            continue
        linked, numbers, issues = linked_paths(readme), {}, {}
        for path in sorted(folder.iterdir()):
            if path.name.startswith(".") or not path.is_file() or path.name == "README.md":
                continue
            rel = show(root, path)
            if not (match := re.fullmatch(r"(\d{4})-([a-z0-9]+(?:-[a-z0-9]+)*)\.md", path.name)):
                errors.append(f"{rel} 文件名应为 NNNN-slug.md")
                continue
            number = match.group(1)
            if number in numbers:
                errors.append(f"{rel} 编号 {number} 与 {numbers[number]} 重复")
            numbers.setdefault(number, path.name)
            if prefix != "KIBI" and path.resolve() not in linked:
                errors.append(f"{rel} 未在 {show(root, readme)} 中登记链接")
            text = path.read_text(encoding="utf-8")
            lines = text.splitlines()
            head = re.match(r"^# (KIBI|ADR|SPEC)-(\d{4}) (.+)$", lines[0] if lines else "")
            if not head:
                errors.append(f"{rel}:1 标题应为 # {prefix}-{number} 中文标题")
            else:
                if (head.group(1), head.group(2)) != (prefix, number):
                    errors.append(
                        f"{rel}:1 标题 {head.group(1)}-{head.group(2)} 与文件名 {prefix}-{number} 不一致"
                    )
                if not re.search(r"[\u4e00-\u9fff]", head.group(3)):
                    errors.append(f"{rel}:1 标题缺少中文标题")
            if prefix == "KIBI":
                issues[path.resolve()] = (rel, number, check_issue(rel, lines, text, errors))
            else:
                found = re.findall(r"(?m)^- 状态：(\S*)\s*$", text.split("\n## ", 1)[0])
                if len(found) != 1:
                    errors.append(f"{rel} 应有一行「- 状态：<值>」")
                elif found[0] not in statuses:
                    errors.append(f"{rel} 状态取值无效：{found[0]}")
        if prefix == "KIBI":
            check_issue_index(root, readme, issues, errors)
    return errors


def check_templates(root):
    folder = root / "doc/templates"
    if not folder.is_dir():
        return []
    readme = folder / "README.md"
    if not readme.is_file():
        return [f"{show(root, readme)} 缺少模板目录索引"]
    linked = linked_paths(readme)
    return [
        f"{show(root, path)} 未在 {show(root, readme)} 中登记"
        for path in sorted(folder.iterdir())
        if path.name != "README.md" and path.resolve() not in linked
    ]


def unsafe(value, basename=False):
    if not isinstance(value, str) or not value or Path(value).is_absolute() or "\\" in value or ":" in value:
        return True
    return ".." in Path(value).parts or (basename and (Path(value).name != value or value in (".", "..")))


def check_manifest(root):
    folder = root / "doc/specs/core-ha"
    manifest = folder / "manifest.json"
    if not manifest.is_file():
        return [f"{show(root, manifest)} 文件不存在"]
    try:
        items = json.loads(manifest.read_text(encoding="utf-8"))
    except ValueError as exc:
        return [f"{show(root, manifest)} JSON 无法解析：{exc}"]
    errors, sources, paths = [], {}, set()
    if not isinstance(items, list) or len(items) != MANIFEST_ITEMS:
        errors.append(
            f"{show(root, manifest)} 应为 {MANIFEST_ITEMS} 项，实际 {len(items) if isinstance(items, list) else '非列表'}"
        )
    if not isinstance(items, list):
        return errors
    for index, item in enumerate(items, 1):
        label = f"{show(root, manifest)}[{index}]"
        if not isinstance(item, dict):
            errors.append(f"{label} 不是对象")
            continue
        source, path = item.get("source"), item.get("path")
        if not isinstance(source, str) or not source:
            errors.append(f"{label} 缺少 source")
        elif unsafe(source):
            errors.append(f"{label} source 不安全：{source}")
        elif source in sources:
            errors.append(f"{label} source 重复：{source}（首次在第 {sources[source]} 项）")
        else:
            sources[source] = index
        if unsafe(path, basename=True):
            errors.append(f"{label} 归档路径不安全：{path}")
        else:
            paths.add(path)
            target = folder / path
            if target.is_symlink():
                errors.append(f"{label} 归档路径不应为符号链接：{path}")
            elif not target.is_file():
                errors.append(f"{label} 归档文件不存在：{path}")
            elif (digest := hashlib.sha256(target.read_bytes()).hexdigest()) != item.get("archived_sha256"):
                errors.append(
                    f"{label} 归档哈希不一致：{path} 记录 {item.get('archived_sha256')} 实际 {digest}"
                )
        for key in ("sha256", "archived_sha256"):
            if not isinstance(item.get(key), str) or not SHA256.fullmatch(item.get(key)):
                errors.append(f"{label} {key} 不是 64 位 sha256")
    if len(paths) != MATERIAL_FILES:
        errors.append(f"{show(root, manifest)} 应映射到 {MATERIAL_FILES} 个唯一归档文件，实际 {len(paths)}")
    actual = {
        p.relative_to(folder).as_posix()
        for p in folder.rglob("*")
        if p.is_file() and p.relative_to(folder).as_posix() not in ("README.md", "manifest.json")
    }
    if len(actual) != MATERIAL_FILES:
        errors.append(f"{show(root, folder)} 应有 {MATERIAL_FILES} 个归档文件，实际 {len(actual)}")
    errors.extend(f"{show(root, folder / name)} 未登记在 manifest.json" for name in sorted(actual - paths))
    stage = folder / STAGE5
    stage_rel = f"{show(root, folder)}/{STAGE5}"
    if stage.is_symlink():
        return errors + [f"{stage_rel} 不应为符号链接"]
    if not stage.is_file():
        return errors + [f"{stage_rel} 文件不存在"]
    rows = {}
    for number, line in enumerate(stage.read_text(encoding="utf-8").splitlines(), 1):
        if match := re.match(r"^\|\s*(E\d{2})\s*\|", line):
            eid = match.group(1)
            if eid in rows:
                errors.append(f"{show(root, stage)}:{number} {eid} 重复（首次在第 {rows[eid]} 行）")
            else:
                rows[eid] = number
    expected = {f"E{i:02d}" for i in range(1, 56)}
    errors.extend(f"{show(root, stage)}:{rows[eid]} 多余编号 {eid}" for eid in sorted(rows.keys() - expected))
    errors.extend(f"{show(root, stage)} 缺少 {eid}" for eid in sorted(expected - rows.keys()))
    return errors


def run(root):
    return check_links(root) + check_topics(root) + check_templates(root) + check_manifest(root)


def main():
    errors = run(ROOT)
    for error in errors:
        print(error)
    if errors:
        print(f"共 {len(errors)} 个问题")
        return 1
    print("文档检查通过")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

#!/usr/bin/env python3
"""KibiKV 内部研发 OINK 阅读站：临时目录构建检查与回环地址预览。"""

from __future__ import annotations

import argparse
import contextlib
import functools
import hashlib
import html
import http.server
import json
import posixpath
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import unicodedata
from dataclasses import dataclass
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit

REPO_ROOT = Path(__file__).resolve().parents[2]
CHECK_BASE_URL, SERVE_HOST, DEFAULT_PORT = "https://portal.internal.invalid/", "127.0.0.1", 1414
MARKER, OINK_VERSION, ISSUE_SECTION = "内部研发资料", "github.com/pgsty/oink v1.9.1", "docs/issues"
ISSUE_FIELDS, EXCLUDED_STATUSES = ("状态", "实现", "评审", "验证"), {"Done", "Rejected", "Superseded"}
HUGO_TIMEOUT_SECONDS = 120
TEXT_ASSET_SUFFIXES = {".html", ".md", ".json", ".txt", ".js", ".css", ".svg"}
# 白名单：仅显式文件与四个目录的本层 README.md、直接 *.md，不递归。
EXPLICIT_SOURCES = (
    ("docs/roadmap", "doc/roadmap_zh.md", 10, True),
    ("docs/workflow", "doc/workflow_zh.md", 20, True),
    ("docs/managed-core", "doc/managed_core_zh.md", 80, False),
    ("docs/validation", "doc/validation/README.md", 90, False),
)
DIRECTORY_SECTIONS = (
    ("docs/issues", "doc/issues", 40),
    ("docs/adr", "doc/adr", 50),
    ("docs/specs", "doc/specs", 60),
    ("docs/templates", "doc/templates", 70),
)
REPO_TOP_LEVEL = {
    "doc",
    "site",
    "pkg",
    "cmd",
    "config",
    "deploy",
    "scripts",
    "internal",
    "third_party",
    "extern",
    "assets",
    "tools",
    "example",
    "ansible",
}
LOCAL_PREFIXES = (
    "/Users/",
    "/home/",
    "/private/",
    "/tmp/",
    "/var/",
    "/etc/",
    "/opt/",
    "/root/",
    "/mnt/",
    "/Volumes/",
    "/Library/",
    "/Applications/",
    "/workspace/",
    "/src/",
)
FORBIDDEN_SUFFIXES = {
    ".toml",
    ".yaml",
    ".yml",
    ".env",
    ".pem",
    ".key",
    ".zip",
    ".tar",
    ".gz",
    ".tgz",
    ".7z",
    ".rar",
    ".pdf",
    ".doc",
    ".docx",
    ".xls",
    ".xlsx",
    ".ppt",
    ".pptx",
    ".png",
    ".jpg",
    ".jpeg",
    ".gif",
    ".webp",
    ".bmp",
    ".ico",
}
H1_RE, H2_RE = re.compile(r"^# (.+?)\s*$"), re.compile(r"^#{2,6}\s+(.*?)\s*#*\s*$")
ISSUE_H1_RE, STATUS_RE = (
    re.compile(r"^#\s+(KIBI-\d{4,})\s+(.+?)\s*$"),
    re.compile(r"^- (状态|实现|评审|验证)：(.*)$"),
)
CJK_RE, FENCE_RE = re.compile(r"[\u3400-\u4dbf\u4e00-\u9fff]"), re.compile(r"^ {0,3}(`{3,}|~{3,})([^\n]*)$")
SHORTCODE_RE, AUTOLINK_RE, INLINE_CODE_RE = (
    re.compile(r"\{\{[<%]"),
    re.compile(r"<([A-Za-z][A-Za-z0-9+.-]*:[^<>\s]+)>"),
    re.compile(r"(`+)(.+?)(?<!`)\1(?!`)"),
)
DANGEROUS_HTML_RE = re.compile(
    r"<\s*/?\s*(?:script|iframe|object|embed|style|link|meta|base|form|input|button|svg|math|video|audio|source|track|canvas|applet|img|a)\b",
    re.IGNORECASE,
)
INLINE_LINK_RE = re.compile(
    r"(?P<img>!?)\[(?P<label>(?:\\.|[^\[\]\\]|\[(?:\\.|[^\[\]\\])*\])*)\]\(\s*(?P<dest><(?:\\.|[^<>\n])+>|(?:\\.|[^()\s\\]|\((?:\\.|[^()\s\\])*\))+)(?:\s+(?P<title>\"(?:\\.|[^\"\\])*\"|'(?:\\.|[^'\\])*'|\((?:\\.|[^()\\])*\)))?\s*\)"
)
REF_DEF_RE = re.compile(
    r"^ {0,3}\[([^\]\n]+)\]:[ \t]*(?:<([^>\n]+)>|(\S+))(?:[ \t]+(\"[^\"\n]*\"|'[^'\n]*'|\([^)\n]*\)))?[ \t]*(?:\r?\n)?$"
)
REF_FULL_RE, REF_SHORT_RE = (
    re.compile(r"(!?)\[((?:\\.|[^\[\]])*)\]\[((?:\\.|[^\[\]])*)\]"),
    re.compile(r"(!?)\[((?:\\.|[^\[\]\\])+)\](?![(\[:])"),
)


class PortalError(Exception):
    """portal 构建、校验或隔离规则失败。"""


@dataclass
class Page:
    route: str
    kind: str
    title: str
    description: str
    weight: int = 0
    top_level: bool = False
    source_rel: str | None = None
    body: str = ""
    issue_id: str | None = None
    issue: dict[str, str] | None = None
    links: tuple[str, ...] = ()
    hints: tuple[str, ...] = ()


@dataclass
class BuiltSite:
    workspace: Path
    out_dir: Path
    base_url: str
    pages: list[Page]
    repo_root: Path

    def cleanup(self):
        shutil.rmtree(self.workspace, ignore_errors=True)


def _has_cjk(value):
    return bool(CJK_RE.search(value))


def _short(text, limit=100):
    text = re.sub(r"\s+", " ", text).strip()
    return text if len(text) <= limit else text[: limit - 1].rstrip() + "…"


def _plain_text(markdown):
    text = re.sub(r"`+([^`]*)`+", r"\1", re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", markdown))
    return _short(re.sub(r"[*_~>#|]", " ", re.sub(r"<[^>]+>", " ", text)))


def _split_inline(text):
    out, pos = [], 0
    for match in INLINE_CODE_RE.finditer(text):
        if match.start() > pos:
            out.append((False, text[pos : match.start()]))
        out.append((True, match.group(0)))
        pos = match.end()
    return out + ([(False, text[pos:])] if pos < len(text) else [])


def _fence_mask(lines):
    mask, fence, flen = [False] * len(lines), "", 0
    for index, line in enumerate(lines):
        if fence:
            mask[index] = True
            if re.match(r"^ {0,3}" + re.escape(fence) + f"{{{flen},}}" + r"[ \t]*$", line):
                fence = ""
        elif match := FENCE_RE.match(line):
            mask[index] = True
            fence, flen = match.group(1)[0], len(match.group(1))
    return mask


def _chunks(text):
    lines = text.splitlines(keepends=True)
    mask = _fence_mask([line.rstrip("\r\n") for line in lines])
    out, buf = [], []
    for line, fenced in zip(lines, mask):
        if not fenced:
            buf.append(line)
            continue
        if buf:
            out.extend(_split_inline("".join(buf)))
            buf = []
        out.append((True, line))
    if buf:
        out.extend(_split_inline("".join(buf)))
    return out


def _check_source_text(text, src_rel):
    if SHORTCODE_RE.search(text):
        raise PortalError(f"{src_rel} 含 Hugo 短代码，内部站禁止可执行内容")
    for protected, chunk in _chunks(text):
        if not protected and DANGEROUS_HTML_RE.search(chunk):
            raise PortalError(f"{src_rel} 含受限原始 HTML 标签，内部站不渲染原始 HTML")


def _description(lines, title_line, mask, fallback):
    for index in range(title_line + 1, len(lines)):
        raw = lines[index].strip() if not mask[index] else ""
        if (
            raw
            and not raw.startswith(("#", "|"))
            and not re.fullmatch(r"[-*_ ]{3,}", raw)
            and (plain := _plain_text(re.sub(r"^(?:[-*+]|\d+[.)])\s+", "", raw.lstrip(">").strip())))
        ):
            return plain
    return _short(fallback)


def _rel(path, root):
    return path.relative_to(root).as_posix()


def _no_symlink(path, root):
    current = root
    for part in path.relative_to(root).parts:
        current = current / part
        if current.is_symlink():
            raise PortalError(f"拒绝符号链接：{_rel(current, root)}")


def _read_regular(path, root, label):
    _no_symlink(path, root)
    try:
        info = path.lstat()
    except FileNotFoundError as exc:
        raise PortalError(f"缺少源稿：{label}") from exc
    if not stat.S_ISREG(info.st_mode):
        raise PortalError(f"源稿不是普通文件：{label}")
    try:
        return path.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        raise PortalError(f"无法读取 {label}：{exc}") from exc


def _section_entries(directory, root, rel_dir):
    _no_symlink(directory, root)
    if not directory.exists():
        raise PortalError(f"缺少必需目录：{rel_dir}")
    if not stat.S_ISDIR(directory.lstat().st_mode):
        raise PortalError(f"{rel_dir} 不是目录")
    entries = []
    for entry in sorted(directory.iterdir(), key=lambda item: item.name):
        if entry.name.startswith("."):
            continue
        if entry.is_symlink():
            raise PortalError(f"拒绝符号链接：{_rel(entry, root)}")
        if (
            not entry.is_dir()
            and stat.S_ISREG(entry.lstat().st_mode)
            and (entry.name == "README.md" or entry.suffix == ".md")
        ):
            entries.append(entry)
    return entries


def _slug(stem, issue_id, used):
    base = (
        issue_id.lower()
        if issue_id
        else re.sub(
            r"[^a-z0-9]+", "-", unicodedata.normalize("NFKD", stem).encode("ascii", "ignore").decode().lower()
        ).strip("-")
    )
    base = base or "page-" + hashlib.sha256(stem.encode()).hexdigest()[:8]
    candidate, suffix = base, 2
    while candidate in used:
        candidate, suffix = f"{base}-{suffix}", suffix + 1
    used.add(candidate)
    return candidate


def _load_page(path, root, route, kind, rel, weight, top_level, is_issue):
    text = _read_regular(path, root, rel)
    text = text.removeprefix("\ufeff")
    if "\x00" in text:
        raise PortalError(f"{rel} 含 NUL 字符，拒绝作为源稿")
    if re.match(r"^(---|\+\+\+)[ \t]*\r?\n", text):
        raise PortalError(f"{rel} 不得包含 YAML/TOML front matter")
    _check_source_text(text, rel)
    lines = text.splitlines()
    mask = _fence_mask(lines)
    if (first := next((i for i, line in enumerate(lines) if line.strip()), None)) is None:
        raise PortalError(f"{rel} 为空")
    h1s = [
        (i, m.group(1).strip()) for i, line in enumerate(lines) if not mask[i] and (m := H1_RE.match(line))
    ]
    header_end = next((i for i, line in enumerate(lines) if not mask[i] and H2_RE.match(line)), len(lines))
    rows = [
        (m.group(1), m.group(2).strip())
        for i, line in enumerate(lines[:header_end])
        if is_issue and not mask[i] and (m := STATUS_RE.match(line))
    ]
    if len(h1s) != 1 or h1s[0][0] != first:
        raise PortalError(f"{rel} 必须以唯一的一级标题（# 标题）开头")
    title_line, title = h1s[0]
    if not _has_cjk(title):
        raise PortalError(f"{rel} 的一级标题需包含中文：{title!r}")
    issue_id = issue = None
    if is_issue:
        match = ISSUE_H1_RE.match(lines[title_line])
        if not match:
            raise PortalError(f"{rel} 的 Issue 标题必须形如「# KIBI-0001 标题」")
        issue_id = match.group(1).upper()
        if not _has_cjk(match.group(2)):
            raise PortalError(f"{rel} 的 Issue 标题需包含中文说明")
        found, order = {}, []
        for key, value in rows:
            if key in found or not value:
                raise PortalError(f"{rel} 的 Issue 字段「{key}」重复或为空")
            found[key] = value
            order.append(key)
        if missing := [key for key in ISSUE_FIELDS if key not in found]:
            raise PortalError(f"{rel} 缺少 Issue 四行状态字段：{', '.join(missing)}")
        if order != list(ISSUE_FIELDS):
            raise PortalError(f"{rel} 的 Issue 状态行需按 状态、实现、评审、验证 顺序独立出现")
        issue = {key: found[key] for key in ISSUE_FIELDS}
        desc = "；".join(f"{key}：{issue[key]}" for key in ISSUE_FIELDS)
    else:
        desc = _description(lines, title_line, mask, title)
    return Page(
        route,
        kind,
        title,
        desc,
        weight,
        top_level,
        rel,
        "\n".join(lines[title_line + 1 :]).strip("\n"),
        issue_id,
        issue,
        (),
        (),
    )


def _discover_raw(root):
    root = root.resolve()
    docs, issue_sources = [], {}
    for route, rel_path, weight, required in EXPLICIT_SOURCES:
        path = root / rel_path
        if not path.exists() and not path.is_symlink():
            if required:
                raise PortalError(f"缺少必需源稿：{rel_path}")
            continue
        docs.append(_load_page(path, root, route, "page", rel_path, weight, True, False))
    for route, rel_dir, weight in DIRECTORY_SECTIONS:
        entries = _section_entries(root / rel_dir, root, rel_dir)
        readmes = [entry for entry in entries if entry.name == "README.md"]
        if len(readmes) != 1:
            raise PortalError(f"{rel_dir} 必须包含且只包含一个本层 README.md")
        docs.append(
            _load_page(readmes[0], root, route, "section", f"{rel_dir}/README.md", weight, True, False)
        )
        used = set()
        for index, entry in enumerate(entry for entry in entries if entry.name != "README.md"):
            rel, is_issue = f"{rel_dir}/{entry.name}", route == ISSUE_SECTION
            page = _load_page(entry, root, "", "page", rel, 10 + index * 10, False, is_issue)
            if page.issue_id:
                if page.issue_id in issue_sources:
                    raise PortalError(
                        f"内部站 Issue 编号重复：{page.issue_id}（{issue_sources[page.issue_id]} 与 {rel}）"
                    )
                issue_sources[page.issue_id] = rel
            page.route = f"{route}/{_slug(entry.stem, page.issue_id if is_issue else None, used)}"
            docs.append(page)
    if len({doc.route for doc in docs}) != len(docs):
        raise PortalError("内部站路由冲突，请检查目录文件名")
    return docs


def _source_map(docs):
    mapping = {doc.source_rel: doc.route for doc in docs}
    for route, rel_dir, _ in DIRECTORY_SECTIONS:
        mapping[rel_dir] = route
        mapping[f"{rel_dir}/README.md"] = route
    if any(doc.source_rel == "doc/validation/README.md" for doc in docs):
        mapping["doc/validation"] = "docs/validation"
    return mapping


def _is_local_host(host):
    value = host.lower().strip("[]")
    return (
        value in {"localhost", "127.0.0.1", "0.0.0.0", "::1"}
        or value.startswith("127.")
        or value.endswith(".localhost")
    )


def _looks_local_path(path):
    value = unquote(path)
    return (
        value.startswith(LOCAL_PREFIXES)
        or value.startswith("~/")
        or bool(re.match(r"^/[A-Za-z]:/|^[A-Za-z]:[\\/]", value))
    )


def _check_remote(parsed, raw, src_rel):
    if not parsed.hostname or _is_local_host(parsed.hostname):
        raise PortalError(f"{src_rel} 禁止链接本机地址：{raw}")
    if _looks_local_path(parsed.path):
        raise PortalError(f"{src_rel} 禁止链接本机路径：{raw}")


def _resolve_dest(raw, src_rel, sources, outputs):
    raw = raw.strip()
    parsed = urlsplit(raw)
    scheme = parsed.scheme.lower()
    if not raw:
        return "keep", raw
    if scheme:
        if scheme not in ("http", "https", "mailto", "tel"):
            raise PortalError(f"{src_rel} 禁止使用 {scheme}: 链接：{raw}")
        if scheme in ("http", "https"):
            _check_remote(parsed, raw, src_rel)
        return "keep", raw
    if raw.startswith("//"):
        _check_remote(parsed, raw, src_rel)
        return "keep", raw
    if raw.startswith(("#", "?")):
        return "keep", raw
    decoded, fragment = unquote(parsed.path), parsed.fragment
    if _looks_local_path(decoded):
        raise PortalError(f"{src_rel} 禁止链接本机路径：{raw}")
    if not decoded:
        return "keep", raw
    suffix = f"#{fragment}" if fragment else ""
    if decoded.startswith("/"):
        stripped = decoded.lstrip("/")
        for candidate in {"/" + stripped, "/" + stripped.rstrip("/") + "/"}:
            if candidate in outputs:
                return "internal", candidate + suffix
        if stripped.split("/", 1)[0] not in REPO_TOP_LEVEL:
            raise PortalError(f"{src_rel} 禁止使用未登记的绝对路径：{raw}")
        rel = posixpath.normpath(stripped)
        if rel == ".." or rel.startswith("../"):
            raise PortalError(f"{src_rel} 链接越出仓库：{raw}")
    else:
        if "\\" in decoded:
            raise PortalError(f"{src_rel} 禁止反斜杠路径：{raw}")
        rel = posixpath.normpath(posixpath.join(posixpath.dirname(src_rel), decoded))
        if rel == ".." or rel.startswith(("../", "/")):
            raise PortalError(f"{src_rel} 链接越出仓库：{raw}")
    if rel in sources:
        route = sources[rel]
        return "internal", (f"/{route}/" if route else "/") + suffix
    return "hint", rel + ("/" if decoded.endswith("/") and not rel.endswith("/") else "") + suffix


def _expand_refs(text, defs):
    def replace(image, label, ref):
        pair = defs.get(re.sub(r"\s+", " ", (ref if ref and ref.strip() else label).strip()).lower())
        if not pair:
            return None
        dest, title = pair
        return f"{image}[{label}]({f'<{dest}>' if any(c.isspace() for c in dest) else dest}{' ' + title if title else ''})"

    text = REF_FULL_RE.sub(lambda m: replace(m.group(1), m.group(2), m.group(3)) or m.group(0), text)
    return REF_SHORT_RE.sub(lambda m: replace(m.group(1), m.group(2), None) or m.group(0), text)


def _rewrite_links(body, src_rel, sources, outputs):
    defs, kept = {}, []
    for protected, chunk in _chunks(body):
        if protected:
            kept.append((True, chunk))
            continue
        lines = []
        for line in chunk.splitlines(keepends=True):
            match = REF_DEF_RE.match(line)
            label, dest = (
                (re.sub(r"\s+", " ", match.group(1).strip()).lower(), match.group(2) or match.group(3))
                if match
                else ("", "")
            )
            if label and dest and label not in defs:
                defs[label] = (dest, match.group(4) or "")
            else:
                lines.append(line)
        kept.append((False, "".join(lines)))
    links, hints, out = [], [], []

    def hint(label, value, image):
        plain = _plain_text(label).strip()
        return (
            (f"{plain}（`{value}`）" if plain else f"`{value}`")
            if image
            else (
                f"`{value}`"
                if not plain or plain in (value, value.split("#", 1)[0])
                else f"{label}（`{value}`）"
            )
        )

    for protected, chunk in kept:
        if protected:
            out.append(chunk)
            continue
        text = _expand_refs(chunk, defs) if defs else chunk
        text = AUTOLINK_RE.sub(
            lambda m: (_resolve_dest(m.group(1), src_rel, sources, outputs), m.group(0))[1], text
        )

        def replace(match):
            image, label, dest, title = (
                match.group("img"),
                match.group("label"),
                match.group("dest"),
                match.group("title") or "",
            )
            is_image = image == "!"
            dest = dest[1:-1] if dest.startswith("<") and dest.endswith(">") else dest
            if not is_image:
                dest = re.sub(r"\\([!\"#$%&'()*+,\-./:;<=>?@\[\\\]^_`{|}~])", r"\1", dest)
            kind, value = _resolve_dest(dest, src_rel, sources, outputs)
            if is_image:
                hints.append(value)
                return hint(label, value, True)
            if kind == "keep":
                return match.group(0)
            if kind == "internal":
                links.append(value)
                return f"{image}[{label}]({value}{' ' + title if title else ''})"
            hints.append(value)
            return hint(label, value, False)

        out.append(INLINE_LINK_RE.sub(replace, text))
    return "".join(out), tuple(dict.fromkeys(links)), tuple(dict.fromkeys(hints))


def _escape_cell(value):
    return value.replace("\\", "\\\\").replace("|", "\\|").replace("\n", " ").strip()


def _escape_label(value):
    return value.replace("[", "\\[").replace("]", "\\]").replace("|", "\\|").strip()


def _route_slug(route):
    return route.rsplit("/", 1)[-1]


def _nav_bullets(pages, skip_route=None):
    lines = []
    for page in pages:
        if page.top_level and page.route != skip_route:
            lines.append(
                f"- [{_escape_label(page.title)}]({f'/{page.route}/' if page.route else '/'})"
                + (f"：{_escape_cell(page.description)}" if page.description else "")
            )
    return "\n".join(lines) if lines else "- 暂无收录页面。"


def _generated_bodies(pages):
    home = next(p for p in pages if p.kind == "home")
    docs = next(p for p in pages if p.route == "docs")
    current = next(p for p in pages if p.route == "docs/in-progress")
    home.body = (
        "本站汇总 KibiKV 内部研发路线图、在办事项、工作流程、架构决策与规格，原稿只在 `doc/` 维护一次。\n\n"
        "## 栏目导航\n\n"
        + _nav_bullets(pages, "")
        + "\n\n## 机器可读入口\n\n- [llms.txt](/llms.txt)\n- [navigation.json](/navigation.json)\n"
        "- [docs/llms-full.txt](/docs/llms-full.txt)\n- 单页 Markdown：在页面地址后追加 `index.md`\n\n## 收录边界\n\n"
        "仅收录白名单源稿；配置、敏感材料、深层原始材料、压缩包、截图与历史报告不进入本站。\n"
    )
    docs.body = (
        "本站只汇集白名单文档，原稿仍只在 `doc/` 中维护一次。\n\n## 分类导航\n\n"
        + _nav_bullets(pages, "docs")
        + "\n\n各栏目页列出专题；在办事项由 Issue 头部四行状态字段自动汇总。\n"
    )
    active = sorted(
        (p for p in pages if p.issue and p.issue["状态"] not in EXCLUDED_STATUSES),
        key=lambda p: (p.issue_id or "", p.route),
    )
    if active:
        rows = ["| Issue | 状态 | 实现 | 评审 | 验证 |", "| --- | --- | --- | --- | --- |"]
        rows += [
            f"| [{_escape_label(p.title)}](/docs/issues/{_route_slug(p.route)}/) | "
            + " | ".join(_escape_cell(p.issue[key]) for key in ISSUE_FIELDS)
            + " |"
            for p in active
        ]
        current.body = (
            "> 本页根据 Issue 文档头部的 `状态`、`实现`、`评审`、`验证` 四行自动生成，"
            "已关闭事项（Done、Rejected、Superseded）不列入；具体内容以各 Issue 页面为准。\n\n"
            + "\n".join(rows)
            + "\n"
        )
    else:
        current.body = "> 当前没有在办事项。\n"


def _make_pages(docs):
    pages = [
        Page(
            "",
            "home",
            "KibiKV 内部研发阅读站",
            "KibiKV 内部研发资料（内部资料）：路线图、在办事项、工作流程、架构决策与规格的维护者入口。",
        ),
        Page("docs", "section", "内部研发文档", "KibiKV 内部研发文档分类索引，仅限研发使用。", 5, True),
        Page("docs/in-progress", "page", "在办事项", "根据 Issue 头部状态字段生成的在办事项导航。", 30, True),
    ]
    sources = _source_map(docs)
    outputs = {"/llms.txt", "/navigation.json", "/docs/llms-full.txt", "/", "/index.md", "/index.html"}
    for route in {doc.route for doc in docs} | {"docs", "docs/in-progress"}:
        if route:
            outputs.update({f"/{route}/", f"/{route}/index.md", f"/{route}/index.html"})
    for doc in docs:
        doc.body, doc.links, doc.hints = _rewrite_links(doc.body, doc.source_rel, sources, outputs)
        pages.append(doc)
    _generated_bodies(pages)
    return pages


def _home_data(pages):
    home = next(p for p in pages if p.kind == "home")
    labels = (
        ("docs/roadmap", "路线图"),
        ("docs/in-progress", "在办事项"),
        ("docs/workflow", "工作流程"),
        ("docs/adr", "决策记录"),
        ("docs/specs", "规格"),
        ("docs", "全部文档"),
    )
    return {
        "sections": ["hero", "markdown"],
        "hero": {
            "eyebrow": "维护者导航",
            "title_lines": [home.title],
            "lead": home.description,
            "actions": [
                {"label": label, "url": f"{route}/"}
                for route, label in labels
                if any(p.route == route for p in pages)
            ],
        },
        "markdown": {"body": home.body.strip() + "\n"},
    }


def _front_matter(page):
    lines = [
        "---",
        f"title: {json.dumps(page.title, ensure_ascii=False)}",
        f"description: {json.dumps(page.description, ensure_ascii=False)}",
    ]
    if page.route == "docs":
        lines.append("outputs: [HTML, markdown, LLMSFULL]")
    if page.weight:
        lines.append(f"weight: {page.weight}")
    return "\n".join(lines + ["---"]) + "\n\n"


def _write_content(content_dir, pages):
    for page in pages:
        path = (
            content_dir / "_index.md"
            if not page.route
            else content_dir / page.route / "_index.md"
            if page.kind == "section"
            else content_dir / f"{page.route}.md"
        )
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(_front_matter(page) + page.body.strip("\n") + "\n", encoding="utf-8")


def _validate_dependencies(root):
    go_mod, go_sum = (_read_regular(root / name, root, name) for name in ("site/go.mod", "site/go.sum"))
    if OINK_VERSION not in go_mod:
        raise PortalError(f"site/go.mod 未固定 {OINK_VERSION}")
    if f"{OINK_VERSION} h1:" not in go_sum:
        raise PortalError(f"site/go.sum 缺少 {OINK_VERSION} 校验记录")
    return go_mod, go_sum


def _validate_config(root):
    config = _read_regular(root / "doc/portal/hugo.yaml", root, "doc/portal/hugo.yaml")
    for marker in (
        "unsafe: false",
        "offline_search: true",
        "offline_search_index: content",
        "missing: error",
    ):
        if marker not in config:
            raise PortalError(f"doc/portal/hugo.yaml 缺少安全约束：{marker}")
    if re.search(r"source:\s*\.\.", config):
        raise PortalError("doc/portal/hugo.yaml 不得挂载仓库路径")
    return config


def _process_output(stdout, stderr):
    parts = []
    for value in (stdout, stderr):
        if value is None:
            continue
        text = value if isinstance(value, str) else value.decode("utf-8", errors="replace")
        if text.strip():
            parts.append(text.strip())
    return "\n".join(parts)


def build_site(root, *, base_url=CHECK_BASE_URL):
    """在临时目录生成最小站点并调用 Hugo 构建，不在仓库写入任何产物。"""
    root = Path(root).resolve()
    base_url = base_url if base_url.endswith("/") else base_url + "/"
    parsed = urlsplit(base_url)
    if parsed.scheme not in ("http", "https") or not parsed.netloc:
        raise PortalError(f"无效的 baseURL：{base_url}")
    pages, (go_mod, go_sum), config = (
        _make_pages(_discover_raw(root)),
        _validate_dependencies(root),
        _validate_config(root),
    )
    if not (hugo := shutil.which("hugo")):
        raise PortalError("未找到 Hugo 可执行文件，请先安装本机 Hugo")
    workspace = Path(tempfile.mkdtemp(prefix="kibikv-portal-"))
    try:
        site_dir = workspace / "site"
        content_dir, data_dir, out_dir = site_dir / "content", site_dir / "data", workspace / "out"
        content_dir.mkdir(parents=True)
        data_dir.mkdir(parents=True)
        for name, text in (("go.mod", go_mod), ("go.sum", go_sum), ("hugo.yaml", config)):
            (site_dir / name).write_text(text, encoding="utf-8")
        (data_dir / "home.json").write_text(
            json.dumps(_home_data(pages), ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
        )
        _write_content(content_dir, pages)
        try:
            proc = subprocess.run(
                [
                    hugo,
                    "--environment",
                    "production",
                    "--minify",
                    "--panicOnWarning",
                    "--printPathWarnings",
                    "--baseURL",
                    base_url,
                    "--destination",
                    str(out_dir),
                ],
                cwd=site_dir,
                text=True,
                capture_output=True,
                timeout=HUGO_TIMEOUT_SECONDS,
                check=False,
            )
        except subprocess.TimeoutExpired as exc:
            output = _process_output(exc.stdout, exc.stderr)
            raise PortalError(
                f"Hugo 构建超时（超过 {HUGO_TIMEOUT_SECONDS} 秒），已终止构建"
                + (f"：\n{output}" if output else "。")
            ) from exc
        except OSError as exc:
            raise PortalError(f"无法执行 Hugo（{hugo}）：{exc}") from exc
        if proc.returncode != 0:
            output = _process_output(proc.stdout, proc.stderr)
            raise PortalError(
                f"Hugo 构建失败（退出码 {proc.returncode}）" + (f"：\n{output}" if output else "。")
            )
        return BuiltSite(workspace, out_dir, base_url, pages, root)
    except Exception:
        shutil.rmtree(workspace, ignore_errors=True)
        raise


@contextlib.contextmanager
def open_site(root, *, base_url=CHECK_BASE_URL):
    site = build_site(root, base_url=base_url)
    try:
        yield site
    finally:
        site.cleanup()


def _md_rel(route):
    return "index.md" if not route else f"{route}/index.md"


def _html_rel(route):
    return "index.html" if not route else f"{route}/index.html"


def _page_url(base_url, route):
    return base_url if not route else f"{base_url}{route}/"


def _docs_pages(pages):
    return [p for p in pages if p.route == "docs" or p.route.startswith("docs/")]


def _is_within(path, root):
    return path == root or root in path.parents


class _LinkCollector(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.urls, self.ids = [], set()

    def handle_starttag(self, tag, attrs):
        self.ids |= {value for key, value in attrs if key == "id" and value}
        self.urls += [value for key, value in attrs if key in ("href", "src") and value]

    handle_startendtag = handle_starttag


def _html_info(text):
    parser = _LinkCollector()
    parser.feed(text)
    return parser.urls, parser.ids


def _markdown_dests(text):
    dests = []
    for protected, chunk in _chunks(text):
        if not protected:
            for match in INLINE_LINK_RE.finditer(chunk):
                dest = match.group("dest")
                dests.append(dest[1:-1] if dest.startswith("<") and dest.endswith(">") else dest)
            dests += [match.group(1) for match in AUTOLINK_RE.finditer(chunk)]
            dests += [
                match.group(2) or match.group(3) or ""
                for line in chunk.splitlines()
                if (match := REF_DEF_RE.match(line))
            ]
    return dests


def _resolve_output_target(out_dir, path):
    clean = unquote(path)
    if any(part == ".." for part in clean.split("/")):
        return None
    rel = clean.lstrip("/")
    candidate = out_dir / "index.html" if not rel else out_dir / rel
    if rel and (rel.endswith("/") or candidate.is_dir()):
        candidate = candidate / "index.html"
    try:
        resolved = candidate.resolve()
    except OSError:
        return None
    return resolved if _is_within(resolved, out_dir.resolve()) and candidate.is_file() else None


def _check_links(site):
    out, base, origin = site.out_dir, site.base_url, urlsplit(site.base_url)
    origin_host, ids_cache, problems = (origin.hostname or "").lower(), {}, []

    def validate(raw_url, page_url, label):
        raw_url = raw_url.strip()
        if not raw_url:
            return
        parsed = urlsplit(urljoin(page_url, raw_url))
        scheme = parsed.scheme.lower()
        host = (parsed.hostname or "").lower()
        if scheme in ("mailto", "tel"):
            return
        if scheme not in ("http", "https"):
            problems.append(f"{label} 含不允许的链接协议：{raw_url}")
            return
        if host != origin_host:
            if not host or _is_local_host(host):
                problems.append(f"{label} 链接到本机地址：{raw_url}")
            return
        if _looks_local_path(parsed.path):
            problems.append(f"{label} 链接到本机路径：{raw_url}")
            return
        target = _resolve_output_target(out, unquote(parsed.path))
        if target is None:
            problems.append(f"{label} 的站内链接找不到产物：{raw_url}")
            return
        fragment = unquote(parsed.fragment)
        if fragment and target.suffix.lower() == ".html":
            if target not in ids_cache:
                ids_cache[target] = _html_info(target.read_text(encoding="utf-8"))[1]
            if fragment not in ids_cache[target]:
                problems.append(f"{label} 的页内锚点不存在：{raw_url}")

    for path in sorted(out.rglob("*")):
        if not path.is_file() or (path.suffix not in (".html", ".md") and path.name != "llms.txt"):
            continue
        rel = path.relative_to(out).as_posix()
        text = path.read_text(encoding="utf-8")
        page_url = base + ("llms.txt" if path.name == "llms.txt" else rel)
        urls = (
            _html_info(text)[0]
            if path.suffix == ".html"
            else _markdown_dests(text)
            if path.suffix == ".md"
            else re.findall(r"\]\(([^)]+)\)", text)
            if path.name == "llms.txt"
            else []
        )
        for url in urls:
            validate(url, page_url, rel)
    if problems:
        raise PortalError(
            "站内链接检查失败：\n"
            + "\n".join(problems[:20])
            + (f"\n…共 {len(problems)} 项" if len(problems) > 20 else "")
        )


def _check_output_scope(site):
    out = site.out_dir
    for suffix, expected in (
        (".md", {_md_rel(p.route) for p in site.pages}),
        (".html", {_html_rel(p.route) for p in site.pages}),
    ):
        if (actual := {p.relative_to(out).as_posix() for p in out.rglob("*" + suffix)}) != expected:
            raise PortalError(
                f"{suffix} 页面集合不符，缺少 {sorted(expected - actual)}，多出 {sorted(actual - expected)}"
            )
    if (out / "doc").exists() or (out / "_print").exists():
        raise PortalError("输出包含多余的工程目录或打印目录")
    jsons = {p.relative_to(out).as_posix() for p in out.rglob("*.json")}
    search = {rel for rel in jsons if rel.startswith("offline-search-index.zh.") and rel.endswith(".json")}
    if "navigation.json" not in jsons or len(search) != 1 or jsons != {"navigation.json"} | search:
        raise PortalError(f"输出 JSON 范围不符：{sorted(jsons)}")
    for path in out.rglob("*"):
        if path.is_symlink():
            raise PortalError(f"输出含符号链接：{path.relative_to(out).as_posix()}")
        if path.is_file() and path.suffix.lower() in FORBIDDEN_SUFFIXES:
            raise PortalError(f"输出含禁止发布的文件类型：{path.relative_to(out).as_posix()}")


def _check_agent_outputs(site):
    out, base, pages = site.out_dir, site.base_url, site.pages
    docs = _docs_pages(pages)
    md_urls = {base + _md_rel(p.route) for p in pages}
    docs_md = {base + _md_rel(p.route) for p in docs}

    def need(path, label):
        if not path.is_file():
            raise PortalError(f"缺少 {label}")
        return path.read_text(encoding="utf-8")

    llms = need(out / "llms.txt", "llms.txt")
    links = set(re.findall(r"\]\(([^)]+)\)", llms))
    expected = md_urls | {base + "navigation.json", base + "docs/llms-full.txt"}
    if links != expected:
        raise PortalError(
            f"llms.txt 范围不符，缺少 {sorted(expected - links)}，多出 {sorted(links - expected)}"
        )
    if MARKER not in llms:
        raise PortalError("llms.txt 缺少内部使用标识")
    nav = json.loads(need(out / "navigation.json", "navigation.json"))
    if (nav.get("schemaVersion"), nav.get("language"), nav.get("baseURL")) != (1, "zh", base):
        raise PortalError("navigation.json 的 schemaVersion、语言或 baseURL 不符")
    nav_md, nav_urls = [], []

    def walk(node):
        nav_md.extend([node["markdown"]] if node.get("markdown") else [])
        nav_urls.extend([node["url"]] if node.get("url") else [])
        if node.get("kind") != "external" and not node.get("title"):
            raise PortalError("navigation.json 节点缺少 title")
        for child in node.get("children", []):
            walk(child)

    walk(nav.get("root", {}))
    if set(nav_md) != md_urls:
        raise PortalError(
            f"navigation.json 页面范围不符，缺少 {sorted(md_urls - set(nav_md))}，多出 {sorted(set(nav_md) - md_urls)}"
        )
    if set(nav_urls) != {_page_url(base, p.route) for p in pages}:
        raise PortalError("navigation.json 的 URL 范围不符")
    full = need(out / "docs/llms-full.txt", "docs/llms-full.txt")
    sources = set(re.findall(r"^Source: (.+)$", full, re.MULTILINE))
    if sources != docs_md:
        raise PortalError(
            f"docs/llms-full.txt 来源范围不符，缺少 {sorted(docs_md - sources)}，多出 {sorted(sources - docs_md)}"
        )
    if missing := [p.title for p in docs if p.title not in full]:
        raise PortalError(f"docs/llms-full.txt 缺少页面标题：{missing[0]}")
    files = list(out.glob("offline-search-index.zh.*.json"))
    if len(files) != 1:
        raise PortalError(f"预期一个中文搜索索引，实际 {len(files)} 个")
    search = json.loads(files[0].read_text(encoding="utf-8"))
    if not isinstance(search, list) or any(
        not isinstance(r, dict) or not isinstance(r.get("ref"), str) for r in search
    ):
        raise PortalError("搜索索引条目缺少 ref")
    rows = {urljoin(base, row["ref"]) + "index.md": row for row in search}
    if set(rows) != docs_md:
        raise PortalError(
            f"中文搜索索引页面范围不符，缺少 {sorted(docs_md - set(rows))}，多出 {sorted(set(rows) - docs_md)}"
        )
    for page in docs:
        row = rows[base + _md_rel(page.route)]
        combined = " ".join(
            str(row.get(key, "")) for key in ("title", "excerpt", "description", "headings", "body")
        )
        if row.get("title") != page.title:
            raise PortalError(f"搜索索引标题不符：{page.route}")
        if not _has_cjk(combined):
            raise PortalError(f"搜索索引缺少中文内容：{page.route}")


def _check_page_content(site):
    out, base = site.out_dir, site.base_url
    for page in site.pages:
        md_rel, html_rel = _md_rel(page.route), _html_rel(page.route)
        md = (out / md_rel).read_text(encoding="utf-8")
        body = (out / html_rel).read_text(encoding="utf-8")
        lines = md.splitlines()
        mask = _fence_mask(lines)
        if (
            sum(not mask[i] and line.startswith("# ") for i, line in enumerate(lines)) != 1
            or (lines[0] if lines else "") != f"# {page.title}"
        ):
            raise PortalError(f"{md_rel} 未以唯一标题开头")
        if md.startswith("---"):
            raise PortalError(f"{md_rel} 含 YAML front matter")
        if page.title not in body and html.escape(page.title) not in body:
            raise PortalError(f"{html_rel} 缺少页面标题：{page.title}")
        if MARKER not in body:
            raise PortalError(f"{html_rel} 缺少内部使用标识")
        for kind, values in (("转换后的站内链接", page.links), ("仓库相对路径提示", page.hints)):
            if missing := [value for value in values if value not in md]:
                raise PortalError(f"{md_rel} 缺少{kind}：{missing[0]}")
        if page.issue:
            for key in ISSUE_FIELDS:
                if (value := page.issue[key]) not in body or f"- {key}：{value}" not in md:
                    raise PortalError(f"{md_rel} 缺少状态行或状态值：{key}：{value}")
        if page.route == "docs/in-progress":
            for other in site.pages:
                if not other.issue_id:
                    continue
                url = f"/docs/issues/{_route_slug(other.route)}/"
                if other.issue["状态"] not in EXCLUDED_STATUSES:
                    if url not in md or url not in body or other.issue_id not in body:
                        raise PortalError(f"{md_rel} 缺少在办事项链接或 Issue 编号：{url}")
                elif url in md or other.issue_id in md or other.issue_id.lower() in md.lower():
                    raise PortalError(f"{md_rel} 不应列出已关闭事项：{other.issue_id}（{url}）")
    home = (out / "index.html").read_text(encoding="utf-8")
    resolved = {urljoin(base, url) for url in _html_info(home)[0]}
    for page in site.pages:
        if page.top_level and page.route and _page_url(base, page.route) not in resolved:
            raise PortalError(f"首页缺少中文导航链接：{_page_url(base, page.route)}")
    for required in ("/llms.txt", "/navigation.json", "/docs/llms-full.txt"):
        if base.rstrip("/") + required not in resolved:
            raise PortalError(f"首页缺少机器入口链接：{required}")
    if "内部资料" not in home:
        raise PortalError("首页缺少明确内用标识")


def _check_leaks(site):
    roots = {str(site.repo_root), str(site.workspace)}
    if (home := str(Path.home())) and len(home) > 3:
        roots.add(home)
    bad = [
        p.relative_to(site.out_dir).as_posix()
        for p in sorted(site.out_dir.rglob("*"))
        if p.is_file()
        and p.suffix.lower() in TEXT_ASSET_SUFFIXES
        and any(len(r) > 3 and r in p.read_text(encoding="utf-8", errors="ignore") for r in roots)
    ]
    if bad:
        raise PortalError("输出含本机绝对路径或用户目录：\n" + "\n".join(dict.fromkeys(bad)))


def check_output(site):
    for check in (_check_output_scope, _check_agent_outputs, _check_page_content, _check_links, _check_leaks):
        check(site)


def preview_url(port):
    if not 1 <= port <= 65535:
        raise PortalError(f"端口必须在 1..65535 之间：{port}")
    return f"http://{SERVE_HOST}:{port}/"


def _port(value):
    if not (value.isdigit() and 1 <= int(value) <= 65535):
        raise argparse.ArgumentTypeError("端口必须是 1..65535 之间的整数")
    return int(value)


class PortalRequestHandler(http.server.SimpleHTTPRequestHandler):
    """只提供构建目录中的普通静态文件，不列目录。"""

    def list_directory(self, path):
        self.send_error(404, "Not Found")

    def translate_path(self, path):
        translated = Path(super().translate_path(path))
        root = Path(self.directory).resolve()
        return str(translated) if _is_within(translated.resolve(), root) else str(root / "__forbidden__")

    def end_headers(self):
        for name, value in (
            ("Cache-Control", "no-store"),
            ("X-Content-Type-Options", "nosniff"),
            ("X-Frame-Options", "DENY"),
            ("Referrer-Policy", "no-referrer"),
            ("X-Robots-Tag", "noindex, nofollow"),
        ):
            self.send_header(name, value)
        super().end_headers()


def serve_site(root, port):
    with open_site(root, base_url=preview_url(port)) as site:
        check_output(site)
        handler = functools.partial(PortalRequestHandler, directory=str(site.out_dir))
        try:
            server = http.server.ThreadingHTTPServer((SERVE_HOST, port), handler)
        except OSError as exc:
            raise PortalError(f"无法绑定 {SERVE_HOST}:{port}：{exc}") from exc
        with server:
            host, bound_port = server.server_address[:2]
            if host != SERVE_HOST:
                raise PortalError(f"预览服务未绑定回环地址：{host}")
            print(f"内部预览：http://{host}:{bound_port}/（仅监听回环地址，Ctrl+C 停止）", flush=True)
            try:
                server.serve_forever()
            except KeyboardInterrupt:
                print("\n已停止预览。", flush=True)


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description="KibiKV 内部研发 OINK 阅读站（仅回环预览）")
    subparsers = parser.add_subparsers(dest="command", required=True)
    subparsers.add_parser("check", help="在临时目录构建并检查内部站")
    serve = subparsers.add_parser("serve", help="在 127.0.0.1 提供临时静态预览")
    serve.add_argument("--port", type=_port, default=DEFAULT_PORT, help="回环监听端口，默认 1414")
    return parser.parse_args(argv)


def main(argv=None):
    args = parse_args(argv)
    try:
        if args.command == "check":
            with open_site(REPO_ROOT, base_url=CHECK_BASE_URL) as site:
                check_output(site)
            print(
                f"检查通过：首页和 {len(site.pages) - 1} 个内部页面，中文搜索、llms.txt、navigation.json、docs/llms-full.txt、页面 Markdown 与站内链接正常。",
                flush=True,
            )
        elif args.command == "serve":
            serve_site(REPO_ROOT, args.port)
        else:
            raise PortalError(f"未知命令：{args.command}")
    except PortalError as exc:
        print(f"检查失败：{exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

"""构建独立用户站，在带前缀的地址下核对 HTML、搜索和 Agent 发布范围。"""

import json
import re
import subprocess
import tempfile
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit

SITE = Path(__file__).resolve().parent
BASE = "https://docs.example.invalid/preview/"
ORIGIN = urlsplit(BASE)


def check_set(label, actual, expected):
    if actual != expected:
        raise SystemExit(
            f"{label} 不符合发布范围，缺少 {sorted(expected - actual)}，多出 {sorted(actual - expected)}"
        )


def navigation(node):
    yield node["markdown"]
    for child in node.get("children", []):
        yield from navigation(child)


class Links(HTMLParser):
    def __init__(self):
        super().__init__()
        self.urls = set()

    def handle_starttag(self, tag, attrs):
        for key, value in attrs:
            if key in ("href", "src") and value:
                self.urls.add(value)


def check_links(out):
    for path in out.rglob("*"):
        if not path.is_file() or path.suffix not in (".html", ".md"):
            continue
        body = path.read_text(encoding="utf-8")
        if path.suffix == ".html":
            links = Links()
            links.feed(body)
            urls = links.urls
        else:
            if "{{<" in body or "{{%" in body:
                raise SystemExit(f"{path} 中残留未展开的短代码")
            urls = re.findall(r"\[[^\]]*\]\(([^)]+)\)", body)

        for url in urls:
            target = urlsplit(urljoin(BASE + path.relative_to(out).as_posix(), url))
            if target.netloc != ORIGIN.netloc:
                continue
            dest = out / unquote(target.path[len(ORIGIN.path):])
            if dest.is_dir():
                dest = dest / "index.html"
            if not target.path.startswith(ORIGIN.path) or not dest.is_file():
                raise SystemExit(f"{path.relative_to(out)} 的链接找不到产物 {url}")


def check_operations(out, docs):
    # 这三个栏目关闭了自动卡片列表，确保用户从栏目正文也能进入每个子页。
    coverage = (SITE.parent / "doc/operations_coverage_zh.md").read_text(encoding="utf-8")
    for section in ("operations", "security", "monitoring"):
        prefix = BASE + f"docs/{section}/"
        children = {url for url in docs if url.startswith(prefix) and url != prefix + "index.md"}
        index = (out / "docs" / section / "index.md").read_text(encoding="utf-8")
        linked = {urljoin(prefix, link) + "index.md" for link in re.findall(r"\]\(([^)]+)\)", index)}
        check_set(f"{section} 栏目入口", linked & children, children)

        entries = re.findall(rf"\]\(\.\./site/content/docs/{section}/([^/)]+)\.md\)", coverage)
        listed = {prefix + name + "/index.md" for name in entries if name != "_index"}
        check_set(f"{section} 运维覆盖清单", listed, children)


def check(out):
    # 从稿件目录推导页面集合，避免另写一份可能过期的路由清单。
    manuscripts = list((SITE / "content/docs").rglob("*.md"))
    readme = (SITE / "README.md").read_text(encoding="utf-8")
    check_set("站点目录", set(re.findall(r"\]\((content/docs/[^)]+\.md)\)", readme)),
              {p.relative_to(SITE).as_posix() for p in manuscripts})
    docs = set()
    for page in manuscripts:
        route = page.parent if page.name in ("_index.md", "index.md") else page.with_suffix("")
        docs.add(BASE + route.relative_to(SITE / "content").as_posix() + "/index.md")
    pages = docs | {BASE + "index.md"}
    check_set("Markdown", {BASE + p.relative_to(out).as_posix() for p in out.rglob("*.md")}, pages)
    check_set("HTML", {BASE + p.relative_to(out).as_posix() for p in out.glob("docs/**/*.html")},
              {url.replace("/index.md", "/index.html") for url in docs})
    nav = json.loads((out / "navigation.json").read_text(encoding="utf-8"))
    check_set("navigation.json", set(navigation(nav["root"])), pages)
    llms = (out / "llms.txt").read_text(encoding="utf-8")
    check_set("llms.txt", set(re.findall(r"\]\(([^)]+)\)", llms)),
              pages | {BASE + "navigation.json", BASE + "docs/llms-full.txt"})
    bundle = (out / "docs/llms-full.txt").read_text(encoding="utf-8")
    check_set("章节全文", set(re.findall(r"^Source: (.+)$", bundle, re.M)), docs)
    search_files = list(out.glob("offline-search-index.zh.*.json"))
    if len(search_files) != 1:
        raise SystemExit(f"预期一个中文搜索索引，实际有 {len(search_files)} 个")
    search = json.loads(search_files[0].read_text(encoding="utf-8"))
    results = {urljoin(BASE, row["ref"]) + "index.md": row["body"] for row in search}
    check_set("中文搜索", set(results), docs)
    check_operations(out, docs)

    for route, marker in (("reference/commands", "global_scan_enabled"),
                          ("reference/defaults", "dedicated_max_connections"),
                          ("reference/defaults", "session_pipeline_bytes"),
                          ("reference/defaults", "acl_backend_max_per_user"),
                          ("operations/recovery", "recovery-ack"),
                          ("operations/proxy-tuning", "proxy_memory_mode"),
                          ("reference/commands", "proxy_unknown_commands"),
                          ("operations/acl", "proxy_enforcing"),
                          ("operations/benchmark", "avg_unique_shards_per_batch"),
                          ("operations/proxy-qps", "ERR proxy qps limit exceeded"),
                          ("operations/rate-limit", "ERR proxy rate limit exceeded"),
                          ("migration/api", "/api/topom/data-migration/preflight/")):
        page = out / "docs" / route
        sources = [(page / name).read_text(encoding="utf-8") for name in ("index.md", "index.html")]
        sources.extend([bundle, results[BASE + f"docs/{route}/index.md"]])
        if any(marker not in body for body in sources):
            raise SystemExit(f"{route} 正文未完整发布，缺少 {marker}")

    if any(out.rglob("*.toml")) or (out / "doc").exists():
        raise SystemExit("发布目录包含配置文件或工程文档目录")
    check_links(out)
    print(f"检查通过，首页和 {len(docs)} 个用户页面，搜索、Agent 输出与站内链接正常。")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        subprocess.run(["hugo", "--environment", "production", "--minify", "--printPathWarnings",
                        "--panicOnWarning", "--baseURL", BASE, "--destination", directory],
                       cwd=SITE, check=True)
        check(Path(directory))

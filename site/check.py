"""构建独立用户站，在带前缀的地址下核对 HTML、搜索和 Agent 发布范围。"""

import json
import os
import re
import subprocess
import tempfile
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit

try:
    import tomllib
except ImportError:  # Python 3.10 仍可构建并检查其他内容。
    tomllib = None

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
        self.current = set()

    def handle_starttag(self, tag, attrs):
        if tag == "a" and dict(attrs).get("aria-current") == "page":
            self.current.add(dict(attrs).get("href"))
        for key, value in attrs:
            if key in ("href", "src") and value:
                self.urls.add(value)


def check_links(out, editions=None, base=BASE):
    origin = urlsplit(base)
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
            target = urlsplit(urljoin(base + path.relative_to(out).as_posix(), url))
            if target.netloc != origin.netloc:
                continue
            # 仅在双版本测试中接受显式提供、实际已构建的另一本手册。
            if editions and target.path in editions and (editions[target.path] / "index.html").is_file():
                continue
            dest = out / unquote(target.path[len(origin.path):])
            if dest.is_dir():
                dest = dest / "index.html"
            if not target.path.startswith(origin.path) or not dest.is_file():
                raise SystemExit(f"{path.relative_to(out)} 的链接找不到产物 {url}")


def task_names(markdown, header):
    # 仅提取指定表格的第一列，允许证据栏填写链接、用例 ID 或尚缺的断言。
    names = []
    in_table = False
    for line in markdown.splitlines():
        if line.startswith(f"| {header} |"):
            in_table = True
        elif not line.startswith("|"):
            in_table = False
        elif in_table and not line.startswith("| ---"):
            names.append(line.split("|", 2)[1].strip())
    if not names or len(names) != len(set(names)) or "" in names:
        raise SystemExit(f"{header}表缺少任务或有重复任务名")
    return set(names)


def check_operations(out, docs):
    coverage = (SITE.parent / "doc/operations_coverage_zh.md").read_text(encoding="utf-8")
    assertions = (SITE.parent / "doc/validation/script_coverage_zh.md").read_text(encoding="utf-8")
    tasks = task_names(coverage, "控制台或部署任务")
    check_set("运维任务与联调断言", task_names(assertions, "运维任务"), tasks)
    # 这三个栏目关闭了自动卡片列表，确保用户从栏目正文也能进入每个子页。
    for section in ("operations", "security", "monitoring"):
        prefix = BASE + f"docs/{section}/"
        children = {url for url in docs if url.startswith(prefix) and url != prefix + "index.md"}
        index = (out / "docs" / section / "index.md").read_text(encoding="utf-8")
        linked = {urljoin(prefix, link) + "index.md" for link in re.findall(r"\]\(([^)]+)\)", index)}
        check_set(f"{section} 栏目入口", linked & children, children)

        entries = re.findall(rf"\]\(\.\./site/content/docs/{section}/([^/)]+)\.md\)", coverage)
        listed = {prefix + name + "/index.md" for name in entries if name != "_index"}
        check_set(f"{section} 运维覆盖清单", listed, children)
    return len(tasks)


def example_sources(manuscripts):
    # 由工程索引区分现行专题和历史资料，避免另存一份排除清单。
    root = SITE.parent
    index = (root / "doc/README.md").read_text(encoding="utf-8")
    current, heading, _ = index.partition("\n## 历史背景\n")
    if not heading:
        raise SystemExit("工程索引缺少「历史背景」分节，无法确定现行示例范围")
    topics = set(re.findall(r"\]\(([\w.-]+\.md)(?:#[^)]*)?\)", current))
    yield from manuscripts
    for topic in sorted(topics):
        yield root / "doc" / topic
    for name in ("README.md", "README_zh.md", "site/README.md", "tools/kibikv-bench/README.md",
                 "doc/validation/linux_validation_sop_zh.md", "scripts/validation/README.md"):
        yield root / name


def check_examples(pages):
    """只解析标明语言的完整示例，不运行示例命令。"""
    if tomllib is None:
        print("Python 3.11 以下跳过 TOML 示例解析")
    fence = re.compile(r"^[ \t]*```(bash|sh|json|toml)[ \t]*\n(.*?)^[ \t]*```[ \t]*$", re.M | re.S)
    for page in pages:
        text = page.read_text(encoding="utf-8")
        for block in fence.finditer(text):
            language, body = block.groups()
            try:
                if language in ("sh", "bash"):
                    subprocess.run(["bash", "--noprofile", "--norc", "-n"], input=body, text=True,
                                   env={}, check=True)
                elif language == "json":
                    json.loads(body)
                elif tomllib:
                    tomllib.loads(body)
            except (ValueError, subprocess.CalledProcessError) as exc:
                line = text.count("\n", 0, block.start()) + 1
                raise SystemExit(f"{page}:{line} 的 {language} 示例语法有误，{exc}") from exc


def check_proxy_flags(out):
    """只比对开关名称，公开字段仍由 defaults 短代码明确列举。"""
    config = (SITE.parent / "config/proxy.toml").read_text(encoding="utf-8")
    flags = set(re.findall(r"^(\w+_enabled)\s*=", config, re.M))
    defaults = (out / "docs/reference/defaults/index.md").read_text(encoding="utf-8")
    published = set(re.findall(r"^(\w+_enabled) = (?:true|false)$", defaults, re.M))
    shared = (SITE.parent / "doc/shared/proxy_commands_zh.md").read_text(encoding="utf-8")
    commands = set(re.findall(r"\b\w+_enabled\b", shared))
    guides = set()
    for page in (out / "docs").rglob("index.md"):
        if page.parent != out / "docs/reference/defaults":
            guides.update(re.findall(r"\b\w+_enabled\b", page.read_text(encoding="utf-8")))
    if flags - guides or commands - (flags & published):
        raise SystemExit(f"Proxy 开关缺操作说明 {sorted(flags - guides)}，"
                         f"共享命令表缺配置或公开默认值 {sorted(commands - (flags & published))}")


def check_guides(out, results, bundle):
    """检查部署后的真实路径和全文，防止只在源码中看得到。"""
    root = SITE.parent
    catalog = json.loads((root / "pkg/alert/guides.json").read_text(encoding="utf-8"))
    helper = (root / "cmd/console/assets/guides.js").read_text(encoding="utf-8")
    routes = set(re.findall(r"\['[^']+', '([a-z0-9/-]+/)',", helper))
    shell = (root / "cmd/console/assets/shell.js").read_text(encoding="utf-8")
    pages = set(re.findall(r'ng-switch-when="([a-z-]+)"', shell))
    routes.update(re.findall(r"\$ctrl\.doc\('([a-z0-9/-]+/)'\)", shell))
    topics = set(re.findall(r"^        ([a-z]+): \[", helper, re.M))
    check_set("控制台帮助", topics, {p for p in pages if not p.endswith("-detail")})
    for key, entry in catalog.items():
        routes.add("troubleshooting/" + entry["manual"] + "/")
        if entry["page"].split("/")[0] not in pages:
            raise SystemExit(f"{key} 关联了无效控制台入口")
        for source in (bundle, results[BASE + "docs/troubleshooting/index.md"],
                       (out / "docs/troubleshooting/index.html").read_text(encoding="utf-8")):
            if key not in source or entry["title"] not in source:
                raise SystemExit(f"排障索引缺少 {key}")
    managed = "docs/operations/managed-core/"
    for source in (bundle, results[BASE + managed + "index.md"],
                   (out / managed / "index.html").read_text(encoding="utf-8")):
        for name in ("failover_mode", "failover_max_replica_down", "import-ha", "primary_still_linked",
                     "shared_tasks", "preview-tasks", "task-change", "task-audit", "task-check", "origin_only",
                     "online_slot_moves", "slot_move_protocol", "--move-slot", "--operation", "slot_target_not_empty",
                     "cluster_directory", "directory_key_file", "register", "detach", "切换 Master", "--switch-master"):
            if name not in source:
                raise SystemExit(f"缺少共享 Core 运维说明 {name}")
    for route in routes:
        if BASE + "docs/" + route + "index.md" not in results:
            raise SystemExit(f"缺少帮助页面 {route}")


def check_walkthroughs(out, results):
    root = SITE.parent
    mock = (root / "cmd/console/assets/mock-api.js").read_text(encoding="utf-8")
    block = mock.split("this.scenes = [", 1)[1].split("].map(", 1)[0]
    scenes = set(re.findall(r"\['([a-z-]+)','[^']+','([a-z/-]+)',", block))
    guide = (out / "docs/quick-start/console/index.md").read_text(encoding="utf-8")
    documented = set(re.findall(r"scenario=([a-z-]+)#/kibikv-demo/([a-z/-]+)", guide))
    if len(scenes) != 9 or not scenes <= documented:
        raise SystemExit(f"演练入口未对齐 {scenes - documented}")
    plans = (out / "docs/deployment/plans/index.md").read_text(encoding="utf-8")
    examples = [json.loads(raw) for raw in re.findall(r"```json\s+(.+?)\s+```", plans, re.S)]
    files = sorted((root / "deploy/plans").glob("*.json"))
    if len(examples) != len(files) or any(json.loads(f.read_text(encoding="utf-8")) not in examples for f in files):
        raise SystemExit("站点清单内容与离线输入不符")
    for path in ("operations/read-routing", "operations/proxy-qps", "operations/hot-key-cache",
                 "operations/mirror", "operations/balance", "operations/ha", "operations/pitr", "migration"):
        body = results[BASE + "docs/" + path + "/index.md"]
        for heading in ("适合场景", "前提与第一步", "代价和边界", "如何验证", "停止与回退"):
            if heading not in body:
                raise SystemExit(f"{path} 缺少操作前判断 {heading}")


# 保留原有诊断字符串检查，其他 Go 源文件只读取注释。按词法跳过字符串、原始字符串和字符。
GO_MESSAGES = {
    "pkg/topom/health_report.go", "pkg/topom/report_metrics.go", "pkg/topom/rollout.go", "cmd/admin/probe.go",
}
GO_TOKENS = re.compile(
    r'`[^`]*`|"(?:\\.|[^"\\\n])*"|\'(?:\\.|[^\'\\\n])*\'|(?P<comment>//[^\n]*|/\*[\s\S]*?\*/)'
)
OLD_TERMS = re.compile(
    r"管理主(?!库|机)|让位|任期|换届|部署代次|选举代际|启动身份|开写和回退|排空号|动态纳管|退管|摘流|手顺|主副本"
    r"|产品(?:名|选择器|角色|列表|筛选)|按产品|当前产品|当前 product\b|Group Master|Logical Master|HA real master"
    r"|未决升主|取消未发送窗口|已隔离原执行节点，确认归档|上次切换原因|新鲜巡检|(?<!恢)复探"
    r"|主节点|从节点|从库|主从|接管记录|接管视图|恢复核对|异主|同址|异址|同代(?:重报|异址|冲突|主库)"
    r"|(?:提升|路由|凭据|slot|显式提升[^，。]*推进)\s*部署版本号"
    r"|同一选主版本(?:内重报|的主库确认)|下发的选主版本已过期"
    r"|(?i:(?:label|title)\s*:\s*['\"](?:avg (?:slaves|sentinels)|masters down|observed (?:slaves|sentinels)|masters)['\"])"
)
# 仅豁免引擎复制关系的具体表述，不跳过所在行的其他词或其他文件中的角色名称。
ENGINE_WORDING = {
    "doc/FAQ_zh.md": ("主从异步复制",),
    "doc/data_migration_zh.md": ("含主从", "单机或主从", "独立主从"),
    "doc/valkey_kibikv_server_zh.md": ("互为主从",),
}


def terminology_sources(manuscripts):
    root = SITE.parent
    assets = root / "cmd/console/assets"
    # 现行专题与示例检查共用工程索引的分界，不对 doc/ 全目录递归。
    yield from example_sources(manuscripts)
    yield from (root / "doc/shared").glob("*.md")
    yield from (SITE / "data").glob("*.yaml")
    yield from assets.glob("*.js")
    for name in ("doc/README.md", "doc/validation/README.md", "doc/validation/script_coverage_zh.md",
                 "deploy/observability/grafana.md", "cmd/console/assets/index.html", "pkg/alert/guides.json",
                 "config/core.toml", "config/proxy.toml", "extern/README.md", *GO_MESSAGES):
        yield root / name
    for name in ("dashboards.py", "rules.py", "timeline.py"):
        yield root / "deploy/observability" / name
    # 同时覆盖独立工具、测试和未提交的文件，无需 Git 或编译对应平台的 Go 包。
    for folder, dirs, names in os.walk(root):
        base = Path(folder)
        dirs[:] = [d for d in dirs if not d.startswith(".") and d not in {
            "bin", "extern", "third_party", "vendor", "node_modules", "public", "tmp", "doc",
        }]
        for name in names:
            if (name.endswith(".go") or name == "README.md") and not (base / name).is_symlink():
                yield base / name


def go_comments(source):
    line, start = 1, 0
    for match in GO_TOKENS.finditer(source):
        if match["comment"] is None:
            continue
        line += source.count("\n", start, match.start())
        start = match.start()
        yield from enumerate(match["comment"].split("\n"), line)


def terminology_issues(path, source):
    if path.endswith(".go") and path not in GO_MESSAGES:
        lines = go_comments(source)
    else:
        lines = enumerate(source.splitlines(), 1)
    history = {"doc/README.md": "## 历史背景", "doc/documentation_review_zh.md": "## Review 记录",
               "doc/validation/README.md": "## 真机环境记录"}.get(path)
    skip = False
    for number, line in lines:
        if history and line.startswith("## "):
            skip = line.rstrip() == history
        if skip:
            continue
        for phrase in ENGINE_WORDING.get(path, ()):
            line = line.replace(phrase, " ")
        for match in OLD_TERMS.finditer(line):
            yield number, match[0]


def check_terminology(manuscripts):
    errors = []
    for path in sorted(set(terminology_sources(manuscripts))):
        name = path.relative_to(SITE.parent).as_posix()
        for number, term in terminology_issues(name, path.read_text(encoding="utf-8")):
            errors.append(f"{name}:{number} 请按 doc/terminology_zh.md 核对「{term}」")
    if errors:
        raise SystemExit("\n".join(errors))


def check(out):
    # 从稿件目录推导页面集合，避免另写一份可能过期的路由清单。
    manuscripts = list((SITE / "content/docs").rglob("*.md"))
    check_terminology(manuscripts)
    check_examples(example_sources(manuscripts))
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
    task_count = check_operations(out, docs)
    check_proxy_flags(out)
    check_guides(out, results, bundle)
    check_walkthroughs(out, results)

    # 每张预置看板应在图解中有一张同名主图，局部示意图可按需增加。
    templates = SITE.parent / "deploy/observability/dashboards"
    screenshots = {f"grafana-{p.stem.removeprefix('kibikv-')}.png" for p in templates.glob("kibikv-*.json")}
    for filename in ("index.html", "index.md"):
        guide = (out / "docs/monitoring/grafana" / filename).read_text(encoding="utf-8")
        missing = screenshots - set(re.findall(r"grafana-[a-z0-9-]+\.png", guide))
        if not screenshots or missing:
            raise SystemExit(f"Grafana 看板图解 {filename} 缺少模板或截图 {sorted(missing)}")

    # 面板和用户页使用同一张表。整表比对可发现很长的页面在搜索或 Agent 输出中被截断。
    metrics = (SITE.parent / "doc/shared/otel_metrics_zh.md").read_text(encoding="utf-8")
    names = set(re.findall(r"^\| `(kibikv_[a-z0-9_]+)`", metrics, re.M))
    page = out / "docs/monitoring/metrics"
    for source, body in (("HTML", (page / "index.html").read_text(encoding="utf-8")),
                         ("Markdown", (page / "index.md").read_text(encoding="utf-8")),
                         ("Agent", bundle), ("搜索", results[BASE + "docs/monitoring/metrics/index.md"])):
        missing = names - set(re.findall(r"kibikv_[a-z0-9_]+", body))
        if not names or missing:
            raise SystemExit(f"OTel 指标字典未完整进入{source}，缺少 {len(missing)} 项 {sorted(missing)[:4]}")

    for route, marker in (("deployment/preflight", "deployment-preflight"),
                          ("deployment/preflight", "proxy.protected.toml"),
                          ("deployment/plans", "--cluster-plan"),
                          ("operations/ha", "dispatch_conflict"),
                          ("reference/commands", "global_scan_enabled"),
                          ("reference/defaults", "dedicated_max_connections"),
                          ("reference/defaults", "session_pipeline_bytes"),
                          ("reference/defaults", "acl_backend_max_per_user"),
                          ("operations/recovery", "recovery-ack"),
                          ("operations/proxy-tuning", "proxy_memory_mode"),
                          ("reference/commands", "proxy_unknown_commands"),
                          ("operations/acl", "proxy_enforcing"),
                          ("operations/benchmark", "avg_unique_shards_per_batch"),
                          ("operations/proxy-qps", "ERR proxy qps limit exceeded"),
                          ("monitoring/history", "KIBIKV_OTEL_ENABLED"),
                          ("monitoring/history", "kibikv_ha_route_convergence_duration_seconds"),
                          ("monitoring/history", "kibikv_ha_identity_probe_duration_seconds"),
                          ("monitoring/history", "kibikv_ha_identity_pending_groups"),
                          ("monitoring/history", "kibikv_ha_identity_recovered_total"),
                          ("monitoring/history", "kibikv_reactor_queue_depth"),
                          ("monitoring/grafana", "请求分阶段耗时"),
                          ("operations/rate-limit", "ERR proxy rate limit exceeded"),
                          ("migration/api", "/api/topom/data-migration/preflight/")):
        page = out / "docs" / route
        sources = [(page / name).read_text(encoding="utf-8") for name in ("index.md", "index.html")]
        sources.extend([bundle, results[BASE + f"docs/{route}/index.md"]])
        if any(marker not in body for body in sources):
            raise SystemExit(f"{route} 正文未完整发布，缺少 {marker}")

    if any(out.rglob("*.toml")) or (out / "doc").exists():
        raise SystemExit("发布目录包含配置文件或工程文档目录")
    # 即使内部稿件被改挂到其他 URL，也要检查搜索和 Agent 导出，而不只查 HTML。
    internal = re.compile(r"(?:KIBI|SPEC|ADR)-[0-9]{4}(?![0-9])|doc/specs/core-ha/|内部研发资料")
    for path in out.rglob("*"):
        if not path.is_file():
            continue
        if path.name.startswith(("KibiKV-Core-", "KibiKV-terms-")):
            raise SystemExit(f"发布目录包含研发附件：{path.relative_to(out)}")
        if path.suffix in {".html", ".md", ".json", ".txt"} and internal.search(path.read_text(encoding="utf-8")):
            raise SystemExit(f"用户站输出含内部研发标识：{path.relative_to(out)}")
    check_links(out)
    print(f"检查通过，首页和 {len(docs)} 个用户页面，{task_count} 项运维任务与覆盖表一致，搜索、Agent 输出与站内链接正常。")


def check_editions(temp):
    # 两次独立产物，同域不同前缀。临时版本名仅出现在测试配置。
    temp.mkdir()
    names = ("preview-ops", "old-example")
    editions = {"/preview/": temp / names[0], "/archive/": temp / names[1]}
    menu = [{"name": name, "version": name, "url": urljoin(BASE, prefix)}
            for name, prefix in zip(names, editions)]
    extra = temp / "menu.json"
    extra.write_text(json.dumps({"params": {"versions": menu}}), encoding="utf-8")
    for version, (prefix, dest) in zip(names, editions.items()):
        subprocess.run(["hugo", "--quiet", "--environment", "production", "--minify", "--panicOnWarning",
                        "--config", "hugo.yaml," + str(extra), "--baseURL", urljoin(BASE, prefix),
                        "--destination", str(dest)], cwd=SITE, check=True,
                       env=dict(os.environ, HUGO_PARAMS_VERSION=version))
        for file in ("docs/reference/versions/index.html", "docs/reference/versions/index.md", "docs/llms-full.txt"):
            if "手册版本　" + version not in (dest / file).read_text(encoding="utf-8"):
                raise SystemExit(f"{version} 缺少手册标识 {file}")
    for prefix, dest in editions.items():
        for page in ("docs/operations/ha/index.html", "docs/reference/versions/index.html"):
            html = (dest / page).read_text(encoding="utf-8")
            links = Links()
            links.feed(html)
            for option in menu:
                if option["url"] not in links.urls:
                    raise SystemExit(f"{page} 缺少可用的版本首页 {option['name']}")
            if urljoin(BASE, prefix) not in links.current:
                raise SystemExit(f"版本菜单未标出当前手册 {prefix}")
        check_links(dest, editions, urljoin(BASE, prefix))
    print("双版本临时站点的版本标识和跨目录首页切换正常。")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        subprocess.run(["hugo", "--environment", "production", "--minify", "--printPathWarnings",
                        "--panicOnWarning", "--baseURL", BASE, "--destination", directory],
                       cwd=SITE, check=True)
        check(Path(directory))
        check_editions(Path(directory) / "_test_versions")

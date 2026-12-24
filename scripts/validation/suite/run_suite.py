#!/usr/bin/env python3
"""One-command KibiKV regression suite for the etcd 3.7 line.

This script starts a shared disposable cluster when needed. The operations
and tls steps own separate local clusters. It runs the scripts in order, tears
the cluster down again and writes one combined report (JSON for tooling plus a
Markdown table that can be pasted into a validation document).

Design notes:

* Every child script keeps its own Evidence JSON. The suite checks the
  script, status, case outcomes and exit code. Child evidence lands in
  ``.runtime/realmachine/<step>-<suite-run-id>.json`` so a suite run is a single
  self-contained bundle.
* Exit codes follow the children: 0 passed, 1 failed, 2 blocked/skipped.
  A step skipped by the operator (``--skip`` / ``--only`` / an opt-in switch)
  is recorded as ``skipped`` and never degrades the suite.
* ``ha`` always runs last (it kills a Group Master and restores the topology)
  and ``browser`` runs before it because the Playwright specs seed and delete
  real data in a one-shot cluster.
* ``KeyboardInterrupt`` and unexpected exceptions still write the report and
  still tear down a cluster this script started.
"""

import argparse
import json
import re
import secrets
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import vlib

SCRIPT = "scripts/validation/suite/run_suite.py"
SUITE_NAME = "codis-regression-suite"
FEATURE = "regression-suite"
SCOPE = (
    "orchestration only: isolated operations environments, one shared etcd-backed cluster, scripts in a fixed "
    "order, one JSON + Markdown report; module-level fault injection and the "
    "formal cutover verdict stay with the feature scripts"
)

GATE_LABEL = "Valkey {}".format(vlib.VALKEY_VERSION)
CLUSTER_PLACEHOLDER = "<cluster.json>"

STEPS = (
    {
        "id": "env-host",
        "title": "主机环境采集",
        "script": "env/collect_env.py",
    },
    {
        "id": "build",
        "title": "构建产物与 CLI 契约",
        "script": "build/run_build_contract.py",
    },
    {
        "id": "gate",
        "title": "Valkey 功能 gate（gotest / 产物检查 / e2e）",
        "script": "valkey/run_functional_gate.py",
    },
    {
        "id": "security",
        "title": "依赖与供应链安全扫描",
        "script": "security/run_dependency_audit.py",
    },
    {
        "id": "operations",
        "title": "独立运维场景（分权、治理、变更、恢复、监控）",
        "script": "operations/run_operations.py",
    },
    {
        "id": "tls",
        "title": "独立 TLS 内核（后端、证书重载、迁移端点）",
        "script": "operations/run_operations.py",
    },
    {
        "id": "setup",
        "title": "拉起一次性验证集群",
        "script": "env/setup_cluster.py",
        "infra": True,
    },
    {
        "id": "env-cluster",
        "title": "集群环境采集",
        "script": "env/collect_env.py",
        "needs_cluster": True,
    },
    {
        "id": "valkey",
        "title": "Valkey 9.2 引擎专项验收（A0-A8）",
        "script": "valkey/run_valkey_engine.py",
        "needs_cluster": True,
    },
    {
        "id": "cluster",
        "title": "集群管理功能（slot / group / 迁移）",
        "script": "cluster/run_cluster_functions.py",
        "needs_cluster": True,
    },
    {
        "id": "proxy",
        "title": "Proxy 功能与协议",
        "script": "proxy/run_proxy_functions.py",
        "needs_cluster": True,
    },
    {
        "id": "acl",
        "title": "ACL 用户与鉴权",
        "script": "acl/run_acl.py",
        "needs_cluster": True,
    },
    {
        "id": "qps",
        "title": "Proxy QPS 限流",
        "script": "qps/run_qps_limit.py",
        "needs_cluster": True,
    },
    {
        "id": "mirror",
        "title": "Proxy 命令镜像（Mirror 一期）",
        "script": "mirror/run_mirror.py",
        "needs_cluster": True,
    },
    {
        "id": "pitr",
        "title": "PITR 数据闪回",
        "script": "pitr/run_pitr.py",
        "needs_cluster": True,
    },
    {
        "id": "rdb",
        "title": "RDB Analysis",
        "script": "rdb/run_rdb_analysis.py",
        "needs_cluster": True,
    },
    {
        "id": "migration",
        "title": "数据迁移控制台",
        "script": "migration/run_migration.py",
        "needs_cluster": True,
    },
    {
        "id": "browser",
        "title": "Console 浏览器备用用例（Playwright，首选 Ego Lite 单独执行）",
        "script": "browser/playwright",
        "needs_cluster": True,
    },
    {
        "id": "benchmark",
        "title": "valkey-benchmark 性能基线",
        "script": "perf/run_benchmark.py",
        "needs_cluster": True,
    },
    {
        "id": "ha",
        "title": "kibikv-ha 故障切换",
        "script": "ha/run_ha.py",
        "needs_cluster": True,
    },
    {
        "id": "teardown",
        "title": "拆除验证集群",
        "script": "env/teardown_cluster.py",
        "infra": True,
    },
)

# Steps the operator may select with --skip / --only; setup and teardown are
# implicit infrastructure and always follow the run.
SELECTABLE_IDS = tuple(spec["id"] for spec in STEPS if not spec.get("infra"))

TIMEOUTS = {
    "env-host": 15 * 60,
    "build": 90 * 60,
    "gate": 120 * 60,
    "security": 90 * 60,
    "operations": 90 * 60,
    "tls": 30 * 60,
    "setup": 30 * 60,
    "env-cluster": 15 * 60,
    "valkey": 60 * 60,
    "cluster": 60 * 60,
    "proxy": 60 * 60,
    "acl": 60 * 60,
    "qps": 60 * 60,
    "mirror": 60 * 60,
    "pitr": 60 * 60,
    "rdb": 60 * 60,
    "migration": 90 * 60,
    "browser": 30 * 60,
    "benchmark": 60 * 60,
    "ha": 30 * 60,
    "teardown": 10 * 60,
}

def build_parser():
    parser = argparse.ArgumentParser(
        description=(
            "Run the KibiKV regression suite in order with a shared validation "
            "cluster and separate local clusters for operations and TLS. "
            "Write one JSON + Markdown report."
        ),
        epilog=(
            "steps: {steps} (setup/teardown follow the run).\n"
            "--list prints the plan (steps, commands, artifacts) without executing."
        ).format(steps=", ".join(SELECTABLE_IDS)),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--repo", help="repository root (default: auto-detected)")
    # 已有调用方可以继续显式指定 Valkey。
    parser.add_argument("--gate", choices=("valkey",), default="valkey", help=argparse.SUPPRESS)
    parser.add_argument(
        "--list",
        action="store_true",
        help="print the plan (steps, commands, gate artifacts) and exit without running",
    )
    parser.add_argument(
        "--output",
        help="suite JSON path (default: <repo>/.runtime/realmachine/suite-<run-id>.json)",
    )
    parser.add_argument(
        "--markdown",
        help="suite Markdown path (default: <repo>/.runtime/realmachine/suite-<run-id>.md)",
    )
    parser.add_argument(
        "--cluster",
        help="reuse a shared cluster.json (operations/tls always create separate local clusters)",
    )
    parser.add_argument(
        "--keep-cluster",
        action="store_true",
        help="start a cluster but do not tear it down at the end",
    )
    parser.add_argument(
        "--product", default="kibikv-validation-suite", help="KibiKV product of the started cluster"
    )
    parser.add_argument("--groups", type=int, default=2, help="number of server groups (default 2)")
    parser.add_argument(
        "--replicas", type=int, default=1, help="replicas per group (default 1)"
    )
    parser.add_argument("--proxies", type=int, default=2, help="number of kibikv-proxy (default 2)")
    parser.add_argument("--no-console", "--no-fe", dest="console", action="store_false", help="do not start kibikv-console")
    parser.add_argument("--etcd-bin", help="local etcd binary for setup, gate, operations and tls")
    parser.add_argument(
        "--etcd-endpoints",
        help="use an existing etcd (comma separated client URLs) instead of a local one",
    )
    parser.add_argument("--etcd-config", help="etcd connection file handed to every component")
    build_mode = parser.add_mutually_exclusive_group()
    build_mode.add_argument(
        "--fast",
        action="store_true",
        help="reuse bin/: build step adds --skip-build --skip-platform, gate runs --only e2e",
    )
    build_mode.add_argument(
        "--with-build",
        action="store_true",
        help="build step keeps make build-all (default; the flag makes the intent explicit)",
    )
    parser.add_argument(
        "--with-gotest", action="store_true", help="build step also runs make gotest"
    )
    parser.add_argument("--with-browser", action="store_true",
                        help="run the Playwright fallback (also --only browser). "
                             "Prefer Ego Lite (ego-browser) separately per the Linux validation SOP")
    parser.add_argument("--with-tls", action="store_true", help="run TLS backend tests with KIBIKV_TEST_TLS_SERVER")
    parser.add_argument("--tls-server", help="TLS-enabled Valkey binary (implies --with-tls)")
    parser.add_argument("--with-benchmark", action="store_true", help="run run_benchmark.py")
    parser.add_argument(
        "--benchmark-n", type=int, default=100000, help="valkey-benchmark requests (default 100000)"
    )
    parser.add_argument(
        "--benchmark-c", type=int, default=50, help="valkey-benchmark clients (default 50)"
    )
    parser.add_argument(
        "--benchmark-pipeline", type=int, default=16, help="valkey-benchmark pipeline (default 16)"
    )
    parser.add_argument("--benchmark-keyspace", type=int, default=10000, help="random keyspace (default 10000)")
    parser.add_argument(
        "--skip",
        action="append",
        choices=SELECTABLE_IDS,
        default=[],
        metavar="STEP",
        help="skip a step (repeatable), e.g. --skip pitr",
    )
    parser.add_argument(
        "--only",
        action="append",
        choices=SELECTABLE_IDS,
        default=[],
        metavar="STEP",
        help="run only these steps (repeatable); implies opt-in and sets up a cluster only if needed",
    )
    parser.add_argument(
        "--stop-on-failure",
        action="store_true",
        help="mark every remaining step skipped after the first failed step",
    )
    parser.set_defaults(console=True)
    return parser


def spec_for(step_id):
    for spec in STEPS:
        if spec["id"] == step_id:
            return spec
    raise vlib.ValidationError("unknown suite step: {}".format(step_id))


BENIGN_LINES = re.compile(r"(evidence written to|suite report|note: |\(\d+\)\s*$)")


def tail_line(text, limit=300):
    """Return the last non-empty line of ``text`` (a short error summary)."""
    lines = [line.strip() for line in str(text or "").splitlines() if line.strip()]
    if not lines:
        return None
    return lines[-1][:limit]


def error_summary(result):
    """Return the most informative line of a failed child's output."""
    lines = [line.strip() for line in str(result.get("stderr") or "").splitlines() if line.strip()]
    for line in reversed(lines):
        if BENIGN_LINES.search(line):
            continue
        return line[:300]
    return tail_line(result.get("stdout"))


def child_error(child):
    """Return ``"<case>: <error>"`` for the first failed/blocked child case."""
    if child.get("error"):
        return str(child["error"])
    for case in (child or {}).get("cases") or []:
        if case.get("status") == "failed":
            return "{}: {}".format(case.get("id"), case.get("error") or "failed")
    for case in child.get("cases") or []:
        if case.get("status") == "blocked":
            return "{} blocked: {}".format(case.get("id"), case.get("reason") or "blocked")
    return None


def child_skip_reason(child):
    """Describe a ``skipped`` child status by the cases it skipped itself."""
    skipped = [
        case.get("id")
        for case in (child or {}).get("cases") or []
        if case.get("status") == "skipped"
    ]
    if skipped:
        return "child case skipped: {}".format(", ".join(skipped))
    return "child exited 2 (skipped or blocked inside the script)"


def read_json(path):
    """Return the parsed JSON document, or None when unreadable."""
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def case_counts(child):
    counts = {"passed": 0, "failed": 0, "blocked": 0, "skipped": 0}
    seen = set()
    if not isinstance(child.get("cases"), list) or not child["cases"]:
        raise vlib.ValidationError("no cases in evidence")
    for case in child["cases"]:
        if not isinstance(case, dict) or not isinstance(case.get("status"), str) or case["status"] not in counts:
            raise vlib.ValidationError("invalid case or non-terminal case status")
        key = case.get("id")
        if not isinstance(key, str) or not key or key in seen:
            raise vlib.ValidationError("missing or duplicate case id: {!r}".format(key))
        seen.add(key)
        counts[case["status"]] += 1
    return counts


def verify_evidence(step, child):
    """核对子进程返回值与本轮证据，空报告、截断和互相矛盾的结果均不能通过。"""
    if child is None:
        raise vlib.ValidationError("missing or invalid JSON evidence")
    if step["id"] in ("env-host", "env-cluster"):
        if child.get("errors") or not child.get("run_id") or not child.get("os"):
            raise vlib.ValidationError("incomplete environment evidence: {}".format(child.get("errors")))
        if step["id"] == "env-cluster":
            info = (child.get("runtime_config") or {}).get("coordinator") or {}
            if info.get("probe_error") or not info.get("topom_lock"):
                raise vlib.ValidationError(info.get("probe_error") or "missing topom lock")
        return "passed" if step["exit_code"] == 0 else "failed"
    if child.get("script") != "scripts/validation/" + step["script"]:
        raise vlib.ValidationError("evidence does not belong to this script")
    if child.get("error") and not child.get("cases"):
        raise vlib.ValidationError(child["error"])
    counts = step["cases"] = case_counts(child)
    if step["id"] in ("operations", "tls"):
        from operations.run_operations import PROFILES
        expected_ids = {key for module in PROFILES[step["id"]] for key, _ in module.CASES}
        if child.get("feature") != step["id"] or {row["id"] for row in child["cases"]} != expected_ids:
            raise vlib.ValidationError("wrong or incomplete operations profile")
    if counts["failed"] or child.get("error") or step["exit_code"] not in (0, 2):
        return "failed"
    if counts["blocked"]:
        expected = "blocked"
    elif counts["skipped"] and step["id"] not in ("build", "gate"):
        expected = "skipped"
    else:
        expected = "passed"
    if child.get("status") != expected or step["exit_code"] != (0 if expected == "passed" else 2):
        raise vlib.ValidationError("inconsistent exit code, evidence status and case results")
    if not counts["passed"] and expected != "blocked":
        raise vlib.ValidationError("no case passed")
    if counts["skipped"]:
        skipped = {c["id"] for c in child["cases"] if c["status"] == "skipped"}
        allowed = {"build": {"gotest", "build-all", "platform-no-redis-host"},
                   "gate": {"build-all"}}
        if not skipped <= allowed.get(step["id"], set()):
            return "blocked"
    return expected


class Suite(object):
    def __init__(self, args, repo):
        self.args = args
        self.repo = repo
        # 防止同秒启动的两个套件共用清单、输出文件或认领对方的进程。
        self.run_id = vlib.new_run_id() + "-" + secrets.token_hex(4)
        self.evidence_dir = repo / ".runtime" / "realmachine"
        self.needs_cluster = any(spec.get("needs_cluster") and self.plan_status(spec) == "run" for spec in STEPS)
        self.output = self._resolve(
            args.output or self.evidence_dir / "suite-{}.json".format(self.run_id)
        )
        self.markdown = self._resolve(
            args.markdown or self.evidence_dir / "suite-{}.md".format(self.run_id)
        )
        self.steps = []
        self.pre_steps = []
        self.planning = False
        self.cluster_path = None
        self.cluster_doc = None
        self.owned_cluster = False
        self.teardown_done = False
        self.stop_triggered = False
        self.browser_stats = None
        self.error = None
        self.prepare_error = None
        self.status = None
        self.duration_sec = 0.0
        self.started = time.monotonic()
        self.head = vlib.git_head(repo)

    @staticmethod
    def _resolve(path):
        return Path(path).expanduser().resolve()

    # ------------------------------------------------------------------
    # paths / bookkeeping
    # ------------------------------------------------------------------
    def evidence_path(self, step_id):
        return self.evidence_dir / "{}-{}.json".format(step_id, self.run_id)

    def log_path(self, step_id):
        return self.evidence_dir / "{}-{}.log".format(step_id, self.run_id)

    def display_path(self, path):
        if not path:
            return "—"
        try:
            return str(Path(path).resolve().relative_to(self.repo))
        except (ValueError, OSError):
            return str(path)

    def new_step(self, spec):
        step = {
            "id": spec["id"],
            "title": spec["title"],
            "script": spec["script"],
            "command": [],
            "exit_code": None,
            "duration_sec": 0.0,
            "status": "running",
            "cases": {"passed": 0, "failed": 0, "blocked": 0, "skipped": 0},
            "evidence": None,
            "log": None,
            "error": None,
            "reason": None,
        }
        self.steps.append(step)
        return step

    def mark(self, step, status, reason=None, error=None):
        step["status"] = status
        step["reason"] = reason
        if error:
            step["error"] = str(error)[:400]
        if self.args.stop_on_failure and status == "failed":
            self.stop_triggered = True
        vlib.log("   {} {}: {}{}".format(
            "->",
            step["id"],
            status,
            " ({})".format(reason) if reason else "",
        ))
        return step

    def _note_skip(self, spec, reason):
        step = self.new_step(spec)
        return self.mark(step, "skipped", reason)

    # ------------------------------------------------------------------
    # execution
    # ------------------------------------------------------------------
    def skip_reason(self, spec):
        step_id = spec["id"]
        if step_id in self.args.skip:
            return "--skip"
        if self.args.only and step_id not in self.args.only and not spec.get("infra"):
            return "--only"
        if step_id == "browser" and not (self.args.with_browser or step_id in self.args.only):
            return "--with-browser not set"
        if step_id == "tls" and not (self.args.with_tls or self.args.tls_server or step_id in self.args.only):
            return "--with-tls not set"
        if step_id == "benchmark" and not (self.args.with_benchmark or step_id in self.args.only):
            return "--with-benchmark not set"
        if spec.get("infra") and not self.needs_cluster:
            return "no cluster required"
        if step_id in ("setup", "teardown") and self.args.cluster:
            return "external cluster"
        if step_id == "teardown" and self.args.keep_cluster:
            return "--keep-cluster"
        return None

    def plan_status(self, spec):
        reason = self.skip_reason(spec)
        return "skip ({})".format(reason) if reason else "run"

    def will_build(self):
        return not self.args.fast and (not self.skip_reason(spec_for("build")) or (
            not self.skip_reason(spec_for("gate")) and "build" not in self.args.skip))

    def plan_command(self, spec):
        step_id = spec["id"]
        if step_id == "setup":
            return None if self.args.cluster else self.setup_command()
        if step_id == "teardown":
            if self.args.cluster or self.args.keep_cluster:
                return None
            return self.teardown_command()
        if step_id == "browser":
            return ["./node_modules/.bin/playwright", "test", "--output", str(self.evidence_path("browser").with_suffix(""))]
        return self.command_for(step_id)

    def print_plan(self):
        """Print every step with its command and status, then return 0."""
        self.planning = True
        try:
            out = sys.stdout
            out.write("suite plan (--list: nothing is executed)\n")
            out.write("  gate: {} — {}\n".format(self.args.gate, GATE_LABEL))
            out.write("  artifacts: {}\n".format(", ".join(vlib.GATE_ARTIFACTS)))
            out.write("  make build-all: {}\n".format("yes" if self.will_build() else "no"))
            cluster = self.args.cluster or "one disposable cluster"
            out.write("  shared cluster: {}\n".format(cluster if self.needs_cluster else "not required"))
            for spec in STEPS:
                out.write("\n[{}] {} — {}\n".format(self.plan_status(spec), spec["id"], spec["title"]))
                out.write("    script: {}\n".format(spec["script"]))
                argv = None if self.skip_reason(spec) else self.plan_command(spec)
                if argv:
                    out.write("    command: {}\n".format(" ".join(str(part) for part in argv)))
        finally:
            self.planning = False
        return 0

    def prepare(self):
        if not self.args.cluster or not self.needs_cluster:
            return
        try:
            self.cluster_path = Path(self.args.cluster).expanduser().resolve()
            self.cluster_doc = vlib.load_cluster(self.cluster_path)
            if self.cluster_doc.get("status") != "ready":
                raise vlib.ValidationError("external cluster is not ready")
        except (OSError, vlib.ValidationError) as err:
            self.prepare_error = str(err)

    def run(self):
        code = None
        try:
            self.prepare()
            if self.prepare_error:
                self.error = self.prepare_error
                vlib.log(self.error)
                self.status = "failed"
            else:
                self.execute()
        except KeyboardInterrupt:
            self.error = "interrupted (KeyboardInterrupt)"
            vlib.log(self.error)
            self.status = "failed"
            code = 1
        except BaseException as err:  # noqa: BLE001 - the report must always be written
            self.error = "uncaught {}: {}".format(type(err).__name__, err)
            vlib.log(self.error)
            self.status = "failed"
            code = 1
        finally:
            self.finish()
        if code is None:
            code = self.exit_code()
        return code

    def finish(self):
        try:
            self.run_teardown()
        except BaseException as err:  # noqa: BLE001 - teardown must never mask the result
            self.status = "failed"
            vlib.log("teardown failed: {}: {}".format(type(err).__name__, err))
            if not self.error:
                self.error = "teardown failed: {}: {}".format(type(err).__name__, err)
        self.duration_sec = round(time.monotonic() - self.started, 3)
        if self.status is None:
            self.status = self.compute_status()
        try:
            self.write()
        except Exception as err:  # noqa: BLE001
            self.status = "failed"
            self.error = "failed to write the suite report: {}: {}".format(type(err).__name__, err)
            vlib.log(self.error)

    def execute(self):
        if not any(self.plan_status(spec) == "run" for spec in STEPS if not spec.get("infra")):
            raise vlib.ValidationError("no step left to run after --only/--skip")
        for spec in STEPS:
            step_id = spec["id"]
            if step_id == "teardown":
                self.run_teardown()
                continue
            reason = self.skip_reason(spec)
            if reason:
                self._note_skip(spec, reason)
                continue
            if self.stop_triggered:
                self._note_skip(spec, "stop-on-failure")
                continue
            if spec.get("needs_cluster") and (not self.cluster_path or (self.cluster_doc or {}).get("status") != "ready"):
                step = self.new_step(spec)
                self.mark(
                    step,
                    "blocked",
                    "cluster unavailable",
                    "setup did not produce a cluster.json",
                )
                continue
            if step_id == "setup":
                self.run_setup(spec)
                continue
            if step_id == "browser":
                self.run_browser(spec)
                continue
            if step_id == "ha":
                try:
                    self.settle_before_ha()
                except vlib.ValidationError as err:
                    self.mark(self.new_step(spec), "failed", error=err)
                    continue
            self.run_script(spec)

    # -- individual runners --------------------------------------------
    def run_script(self, spec):
        step_id = spec["id"]
        argv = self.command_for(step_id)
        evidence = self.evidence_path(step_id)
        step = self.new_step(spec)
        step["command"] = argv
        step["evidence"] = str(evidence)
        step["log"] = str(self.log_path(step_id))
        if evidence.exists():
            return self.mark(step, "failed", error="evidence path already exists: {}".format(evidence))
        vlib.log("== step {}: {}".format(step_id, spec["title"]))
        started = time.monotonic()
        try:
            result = vlib.run(
                argv,
                cwd=self.repo,
                timeout=TIMEOUTS.get(step_id, 60 * 60),
                check=False,
                log_path=step["log"],
                truncate=False,
                interrupt_grace=120 if step_id in ("operations", "tls") else 0,
            )
        except KeyboardInterrupt:
            step["duration_sec"] = round(time.monotonic() - started, 3)
            self.mark(step, "failed", error="interrupted (KeyboardInterrupt)")
            raise
        step["duration_sec"] = round(time.monotonic() - started, 3)
        step["exit_code"] = result["returncode"]
        child = read_json(evidence)
        try:
            status = verify_evidence(step, child)
        except vlib.ValidationError as err:
            summary = error_summary(result) if result["returncode"] else None
            return self.mark(step, "failed", error="{}: {}".format(err, summary) if summary else err)
        reason = child_skip_reason(child) if status == "skipped" else None
        error = None
        if status in ("failed", "blocked"):
            error = child_error(child) or (child_skip_reason(child) if child.get("status") == "skipped" else None)
            error = error or error_summary(result)
            if result.get("timed_out"):
                error = "timeout after {}s{}".format(
                    TIMEOUTS.get(step_id), " ({})".format(error) if error else ""
                )
        self.mark(step, status, reason=reason, error=error)
        return step

    def command_for(self, step_id):
        python = sys.executable
        repo = str(self.repo)
        evidence = str(self.evidence_path(step_id))
        scripts = self.repo / "scripts" / "validation"
        if self.cluster_path:
            cluster = str(self.cluster_path)
        else:
            cluster = CLUSTER_PLACEHOLDER if self.planning else ""

        if step_id in ("env-host",):
            return [
                python,
                str(scripts / "env" / "collect_env.py"),
                "--repo",
                repo,
                "--output",
                evidence,
            ]
        if step_id == "env-cluster":
            return [
                python,
                str(scripts / "env" / "collect_env.py"),
                "--repo",
                repo,
                "--cluster",
                cluster,
                "--output",
                evidence,
            ]
        if step_id == "build":
            argv = [
                python,
                str(scripts / "build" / "run_build_contract.py"),
                "--repo",
                repo,
                "--output",
                evidence,
            ]
            if self.args.fast:
                argv.extend(["--skip-build", "--skip-platform"])
            if self.args.with_gotest:
                argv.append("--with-gotest")
            return argv
        if step_id == "gate":
            argv = [
                python,
                str(scripts / "valkey" / "run_functional_gate.py"),
                "--repo",
                repo,
                "--output",
                evidence,
            ]
            if self.args.fast or not self.args.only or "build" in self.args.only or "build" in self.args.skip:
                argv.append("--skip-build")
            if self.args.fast:
                argv.extend(["--only", "e2e"])
            if self.args.etcd_bin:
                argv.extend(["--etcd-bin", str(self.args.etcd_bin)])
            return argv
        if step_id == "security":
            return [
                python,
                str(scripts / "security" / "run_dependency_audit.py"),
                "--repo",
                repo,
                "--output",
                evidence,
            ]
        if step_id in ("operations", "tls"):
            argv = [python, str(scripts / "operations" / "run_operations.py"), "--profile", step_id,
                    "--repo", repo, "--output", evidence]
            if self.args.etcd_bin:
                argv.extend(["--etcd-bin", str(self.args.etcd_bin)])
            if step_id == "tls" and self.args.tls_server:
                argv.extend(["--tls-server", str(self.args.tls_server)])
            return argv
        scenario_scripts = {
            "valkey": "valkey/run_valkey_engine.py",
            "cluster": "cluster/run_cluster_functions.py",
            "proxy": "proxy/run_proxy_functions.py",
            "acl": "acl/run_acl.py",
            "qps": "qps/run_qps_limit.py",
            "mirror": "mirror/run_mirror.py",
            "pitr": "pitr/run_pitr.py",
            "rdb": "rdb/run_rdb_analysis.py",
            "migration": "migration/run_migration.py",
            "ha": "ha/run_ha.py",
        }
        if step_id in scenario_scripts:
            return [
                python,
                str(scripts / scenario_scripts[step_id]),
                "--repo",
                repo,
                "--cluster",
                cluster,
                "--output",
                evidence,
            ]
        if step_id == "benchmark":
            return [
                python,
                str(scripts / "perf" / "run_benchmark.py"),
                "--repo",
                repo,
                "--cluster",
                cluster,
                "--output",
                evidence,
                "--n",
                str(self.args.benchmark_n),
                "--c",
                str(self.args.benchmark_c),
                "--pipeline",
                str(self.args.benchmark_pipeline),
                "--keyspace",
                str(self.args.benchmark_keyspace),
            ]
        raise vlib.ValidationError("no command defined for step {}".format(step_id))

    def setup_command(self):
        evidence = self.evidence_path("setup")
        workdir = self.evidence_dir / "suite-cluster-{}".format(self.run_id)
        argv = [
            sys.executable,
            str(self.repo / "scripts" / "validation" / "env" / "setup_cluster.py"),
            "--repo",
            str(self.repo),
            "--product",
            self.args.product,
            "--groups",
            str(self.args.groups),
            "--replicas",
            str(self.args.replicas),
            "--proxies",
            str(self.args.proxies),
            "--workdir",
            str(workdir),
            "--output",
            str(evidence),
        ]
        argv.append("--console" if self.args.console else "--no-console")
        if self.args.etcd_bin:
            argv.extend(["--etcd-bin", str(self.args.etcd_bin)])
        if self.args.etcd_endpoints:
            argv.extend(["--etcd-endpoints", str(self.args.etcd_endpoints)])
        if self.args.etcd_config:
            argv.extend(["--etcd-config", str(self.args.etcd_config)])
        return argv

    def teardown_command(self):
        cluster = str(self.cluster_path) if self.cluster_path else CLUSTER_PLACEHOLDER
        return [
            sys.executable,
            str(self.repo / "scripts" / "validation" / "env" / "teardown_cluster.py"),
            "--cluster",
            cluster,
            "--output",
            str(self.evidence_path("teardown")),
        ]

    def run_setup(self, spec):
        evidence = self.evidence_path("setup")
        argv = self.setup_command()
        step = self.new_step(spec)
        step.update(command=argv, evidence=str(evidence), log=str(self.log_path("setup")))
        if evidence.exists():
            return self.mark(step, "failed", error="setup manifest already exists: {}".format(evidence))
        vlib.log("== step setup: {}".format(spec["title"]))
        started = time.monotonic()
        try:
            result = vlib.run(argv, cwd=self.repo, timeout=TIMEOUTS["setup"], check=False,
                              log_path=step["log"], truncate=False)
        finally:
            step["duration_sec"] = round(time.monotonic() - started, 3)
            # 按本轮指定的清单和目录标记认领，不从日志里猜测要清理的路径。
            doc = read_json(evidence)
            workdir = Path(argv[argv.index("--workdir") + 1])
            if (doc and doc.get("workdir") == str(workdir) and doc.get("product") == self.args.product
                    and vlib.owns_workdir(doc, workdir)):
                self.cluster_path = evidence
                self.cluster_doc = doc
                self.owned_cluster = True
        step["exit_code"] = result["returncode"]
        if result["returncode"] != 0 or not self.owned_cluster or doc.get("status") != "ready":
            error = error_summary(result) if result["returncode"] else "missing or invalid ready cluster manifest"
            if result.get("timed_out"):
                error = "timeout after {}s".format(TIMEOUTS["setup"])
            self.mark(step, "failed", error=error)
            return
        self.mark(step, "passed")

    def settle_before_ha(self):
        """Hand slot mappings back to the core before ``ha`` runs.

        ``cluster`` uses ``--slot-action``/``--rebalance``,
        which marks the receiving groups ``out_of_sync``; only an explicit
        resync clears that flag (``setup_cluster.py`` and ``run_ha.py`` do the
        same after their own slot work). ``run_ha.py``'s precheck requires every
        group synced, so the suite restores the state ``setup_cluster.py``
        establishes -- and only when the flag is actually set.
        """
        core = (self.cluster_doc or {}).get("core") or {}
        if not core.get("port"):
            return
        cluster = self.cluster_doc
        problems = vlib.group_problems(vlib.topom_stats(cluster))
        if not any("out_of_sync" in problem for problem in problems):
            return
        vlib.log("pre-ha settle: groups {}, resync-group --all".format(problems))
        result = vlib.admin_cmd(
            self.repo, core["port"], "--resync-group", "--all", timeout=60, check=False
        )
        after = []
        try:
            vlib.wait_groups_synced(cluster, timeout=90)
        except vlib.ValidationError as err:
            after = [str(err)]
        self.pre_steps.append(
            {
                "at": vlib.utc_now(),
                "action": "resync-group --all before ha",
                "reason": "slots were reassigned by earlier steps, which marks groups out_of_sync",
                "command": result["command"],
                "exit_code": result["returncode"],
                "problems_before": problems,
                "problems_after": after,
            }
        )
        if result["returncode"] or after:
            raise vlib.ValidationError("pre-HA resync failed: {}".format(after or error_summary(result)))

    def run_browser(self, spec):
        step = self.new_step(spec)
        if not ((self.cluster_doc or {}).get("console") or {}).get("url"):
            return self.mark(step, "blocked", "Console not available")
        browser_dir = self.repo / "scripts" / "validation" / "browser"
        if not (browser_dir / "node_modules/.bin/playwright").is_file():
            return self.mark(step, "blocked", "Playwright fallback missing. Prefer Ego Lite (ego-browser) "
                             "separately or see scripts/validation/browser/README.md")
        evidence = self.evidence_path("browser")
        if evidence.exists():
            return self.mark(step, "failed", error="browser evidence already exists")
        command = self.plan_command(spec)
        step.update(command=command, evidence=str(evidence), log=str(self.log_path("browser")))
        vlib.log("== step browser: {}".format(spec["title"]))
        started = time.monotonic()
        # 测试辅助函数优先读环境变量。套件只操作本轮清单，避免沿用终端中的其他集群。
        env = {prefix + name: "" for prefix in ("KIBIKV_", "CODIS_")
               for name in ("CONSOLE_URL", "FE_URL", "PRODUCT", "CORE_ADDR", "DASHBOARD_ADDR", "XAUTH", "PITR_MASTER")}
        env.update(KIBIKV_CLUSTER=str(self.cluster_path), CODIS_CLUSTER=str(self.cluster_path),
                   KIBIKV_CONSOLE_URL=self.cluster_doc["console"]["url"],
                   PLAYWRIGHT_JSON_OUTPUT_NAME=str(evidence), PLAYWRIGHT_JSON_OUTPUT_FILE=str(evidence))
        evidence.parent.mkdir(parents=True, exist_ok=True)
        # 让 JSON reporter 直接写本轮独立文件，防止复用上次报告或从日志误读统计。
        result = vlib.run(
            command, cwd=browser_dir, timeout=TIMEOUTS["browser"], check=False,
            log_path=step["log"], truncate=False,
            env=env,
        )
        step["duration_sec"] = round(time.monotonic() - started, 3)
        step["exit_code"] = result["returncode"]
        report = read_json(evidence) or {}
        stats = report.get("stats")
        fields = ("expected", "flaky", "unexpected", "skipped")
        if not isinstance(stats, dict) or not all(type(stats.get(k)) is int and stats[k] >= 0 for k in fields):
            return self.mark(step, "failed", error=error_summary(result) or "invalid Playwright report")
        counts = step["cases"]
        counts.update(passed=stats["expected"] + stats["flaky"], failed=stats["unexpected"],
                      skipped=stats["skipped"])
        self.browser_stats = dict(counts, flaky=stats["flaky"], source="Playwright JSON", evidence=str(evidence))
        if result["returncode"] or counts["failed"] or report.get("errors"):
            return self.mark(step, "failed", error=error_summary(result) or "Playwright reported failures")
        if not counts["passed"]:
            return self.mark(step, "blocked", "no Playwright tests passed")
        return self.mark(step, "passed")

    def run_teardown(self):
        if self.teardown_done:
            return
        self.teardown_done = True
        spec = spec_for("teardown")
        if not self.owned_cluster:
            step = self.new_step(spec)
            self.mark(step, "skipped", "external cluster" if self.args.cluster else "no cluster")
            return
        if self.args.keep_cluster and (self.cluster_doc or {}).get("status") == "ready":
            step = self.new_step(spec)
            self.mark(step, "skipped", "--keep-cluster")
            return

        evidence = self.evidence_path("teardown")
        argv = self.teardown_command()
        step = self.new_step(spec)
        step["command"] = argv
        step["evidence"] = str(evidence)
        step["log"] = str(self.log_path("teardown"))
        vlib.log("== step teardown: {}".format(spec["title"]))
        started = time.monotonic()
        result = vlib.run(
            argv,
            cwd=self.repo,
            timeout=TIMEOUTS["teardown"],
            check=False,
            log_path=step["log"],
            truncate=False,
        )
        step["duration_sec"] = round(time.monotonic() - started, 3)
        step["exit_code"] = result["returncode"]
        report = read_json(evidence)
        errors = (report or {}).get("errors") or []
        error = None
        if result["returncode"] != 0 or errors:
            if errors:
                error = "; ".join(
                    "{}: {}".format(item.get("kind") or item.get("name"), item.get("error") or item.get("status"))
                    for item in errors[:3]
                )
            else:
                error = error_summary(result) or "teardown exited {}".format(result["returncode"])
        elif (not report or report.get("cluster") != str(self.cluster_path)
              or report.get("ports_released") is not True or report.get("workdir_removed") is not True):
            error = "missing or incomplete teardown evidence"
        self.mark(step, "failed" if error else "passed", error=error)

    # ------------------------------------------------------------------
    # summary
    # ------------------------------------------------------------------
    def compute_status(self):
        states = [step["status"] for step in self.steps]
        if self.error or "failed" in states or "running" in states:
            return "failed"
        if "blocked" in states:
            return "blocked"
        return "passed"

    def exit_code(self):
        status = self.status or self.compute_status()
        if status == "failed":
            return 1
        if status == "blocked":
            return 2
        return 0

    def totals(self):
        totals = {"passed": 0, "failed": 0, "blocked": 0, "skipped": 0}
        for step in self.steps:
            for key in totals:
                totals[key] += int(step["cases"].get(key) or 0)
        return totals

    def etcd_info(self):
        coordinator = (self.cluster_doc or {}).get("coordinator") or {}
        if not coordinator:
            return None
        return {
            "mode": coordinator.get("mode"),
            "type": coordinator.get("type"),
            "endpoints": coordinator.get("endpoints"),
            "version": coordinator.get("version"),
        }

    def product(self):
        if self.args.cluster and self.cluster_doc:
            return self.cluster_doc.get("product") or self.args.product
        return (self.cluster_doc or {}).get("product") or self.args.product

    def notes(self):
        notes = []
        for step in self.steps:
            if step["status"] == "skipped":
                notes.append("skipped: {} ({})".format(step["id"], step["reason"] or "operator"))
            elif step["status"] == "blocked":
                notes.append(
                    "blocked: {} ({})".format(step["id"], step["error"] or step["reason"] or "cluster unavailable")
                )
            elif step["status"] == "failed":
                notes.append("failed: {} ({})".format(step["id"], step["error"] or "see evidence"))
        for pre in self.pre_steps:
            notes.append(
                "pre-ha settle: {} (before: {}; after: {})".format(
                    pre["action"],
                    "; ".join(pre["problems_before"]) or "clean",
                    "; ".join(pre["problems_after"]) or "groups synced",
                )
            )
        if self.browser_stats:
            notes.append(
                "browser stats: passed={} failed={} skipped={} (source: {})".format(
                    self.browser_stats["passed"],
                    self.browser_stats["failed"],
                    self.browser_stats["skipped"],
                    self.browser_stats["source"],
                )
            )
        if self.args.fast:
            notes.append("fast mode: build step skipped build-all/platform, gate ran --only e2e")
        notes.append("gate: {} — {}".format(self.args.gate, GATE_LABEL))
        if self.args.cluster:
            notes.append("external cluster used; setup and teardown skipped")
        if self.args.keep_cluster:
            notes.append("cluster kept on disk (--keep-cluster)")
        if self.error:
            notes.append("suite error: {}".format(self.error))
        return notes

    def to_dict(self):
        head = self.head or {}
        payload = {
            "suite": SUITE_NAME,
            "script": SCRIPT,
            "run_id": self.run_id,
            "feature": FEATURE,
            "scope": SCOPE,
            "generated_at": vlib.utc_now(),
            "host": vlib.host_summary(),
            "head": head,
            "product": self.product(),
            "cluster": str(self.cluster_path) if self.cluster_path else None,
            "etcd": self.etcd_info(),
            "gate": self.args.gate,
            "gate_artifacts": vlib.GATE_ARTIFACTS,
            "fast": bool(self.args.fast),
            "with_build": self.will_build(),
            "with_gotest": bool(self.args.with_gotest and not self.skip_reason(spec_for("build"))),
            "with_browser": self.plan_status(spec_for("browser")) == "run",
            "with_tls": self.plan_status(spec_for("tls")) == "run",
            "with_benchmark": self.plan_status(spec_for("benchmark")) == "run",
            "benchmark": {
                "n": self.args.benchmark_n,
                "c": self.args.benchmark_c,
                "pipeline": self.args.benchmark_pipeline,
                "keyspace": self.args.benchmark_keyspace,
            },
            "keep_cluster": bool(self.args.keep_cluster),
            "stop_on_failure": bool(self.args.stop_on_failure),
            "selection": {"skip": list(self.args.skip or ()), "only": list(self.args.only or ())},
            "pre_steps": self.pre_steps,
            "steps": self.steps,
            "status": self.status or self.compute_status(),
            "totals": self.totals(),
            "duration_sec": self.duration_sec,
            "notes": self.notes(),
            "error": self.error,
        }
        if self.browser_stats:
            payload["browser"] = self.browser_stats
        return payload

    def render_markdown(self):
        head = self.head or {}
        commit = head.get("commit") or "<unknown>"
        short = commit[:12] if commit and commit != "<unknown>" else commit
        etcd = self.etcd_info() or {}
        endpoints = etcd.get("endpoints") or []
        totals = self.totals()
        status = self.status or self.compute_status()
        lines = [
            "# KibiKV 回归套件：{}".format(self.run_id),
            "",
            "- HEAD: `{}`{}{}".format(
                short,
                " ({})".format(head.get("branch")) if head.get("branch") else "",
                " · dirty" if head.get("dirty") else "",
            ),
            "- 主机: {} ({}, python {})".format(
                (vlib.host_summary() or {}).get("platform"),
                (vlib.host_summary() or {}).get("machine"),
                (vlib.host_summary() or {}).get("python"),
            ),
            "- product: `{}`".format(self.product()),
            "- gate: `{}` — {}".format(self.args.gate, GATE_LABEL),
            "- cluster.json: `{}`".format(self.display_path(self.cluster_path) if self.cluster_path else "—"),
            "- etcd: {}{}".format(
                etcd.get("mode") or "—",
                " · {}".format(", ".join(str(item) for item in endpoints)) if endpoints else "",
            ),
            "- 耗时: {:.1f}s".format(self.duration_sec),
            "- 状态: {}".format(status),
            "- 用例合计: passed={passed} failed={failed} blocked={blocked} skipped={skipped}".format(**totals),
            "",
            "| 步骤 | 脚本 | 结果 | passed/failed/blocked/skipped | 耗时(s) | 证据 |",
            "| --- | --- | --- | --- | --- | --- |",
        ]
        for step in self.steps:
            cases = step["cases"]
            lines.append(
                "| {} | `{}` | {} | {}/{}/{}/{} | {:.1f} | `{}` |".format(
                    step["id"],
                    step["script"],
                    step["status"],
                    cases["passed"],
                    cases["failed"],
                    cases["blocked"],
                    cases["skipped"],
                    float(step["duration_sec"] or 0.0),
                    self.display_path(step["evidence"]),
                )
            )
        notes = self.notes()
        lines.extend(["", "## notes", ""])
        if notes:
            lines.extend("- {}".format(note) for note in notes)
        else:
            lines.append("- 无")
        lines.append("")
        return "\n".join(lines)

    def write(self):
        payload = self.to_dict()
        text = self.render_markdown()
        self.markdown.parent.mkdir(parents=True, exist_ok=True)
        self.markdown.write_text(text, encoding="utf-8")
        vlib.save_cluster(payload, self.output)
        vlib.log("suite JSON written to {}".format(self.output))
        vlib.log("suite Markdown written to {}".format(self.markdown))
        sys.stdout.write(text)


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    repo = vlib.find_repo(args.repo)
    suite = Suite(args, repo)
    if not any(not suite.skip_reason(spec_for(key)) for key in SELECTABLE_IDS):
        parser.error("no step left to run after --only/--skip")
    if suite.markdown == suite.output:
        parser.error("--output and --markdown must be different paths")
    if args.list:
        return suite.print_plan()
    vlib.log(
        "suite {}: repo={} product={} gate={} fast={} browser={} benchmark={}".format(
            suite.run_id,
            repo,
            suite.product(),
            args.gate,
            args.fast,
            not suite.skip_reason(spec_for("browser")),
            not suite.skip_reason(spec_for("benchmark")),
        )
    )
    return suite.run()


if __name__ == "__main__":
    sys.exit(main())

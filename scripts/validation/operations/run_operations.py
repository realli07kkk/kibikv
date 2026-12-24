#!/usr/bin/env python3
"""对独立单机集群执行运维场景，禁止传入已有集群或外部协调器。"""

import argparse
from contextlib import contextmanager
import os
from pathlib import Path
import secrets
import shutil
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import vlib
from operations import (backups, console, diagnostics, ingress, monitoring, outbound, parameters,
                        recovery, topology, traffic, transfer)
from operations.lab import Lab

SCRIPT = "scripts/validation/operations/run_operations.py"
PROFILES = {
    "operations": (console, traffic, parameters, diagnostics, monitoring, transfer, topology, backups, recovery, ingress),
    "tls": (outbound,),
}
CASES = [(name, fn) for modules in PROFILES.values() for module in modules for name, fn in module.CASES]


@contextmanager
def local_environment():
    # 防止本机运维配置改变临时 etcd 的数据目录，或让 CLI 携带外部管理身份。
    prefixes = ("ETCD_", "ETCDCTL_", "KIBIKV_ETCDCTL_", "CODIS_ETCDCTL_", "KIBIKV_CORE_",
                "KIBIKV_DASHBOARD_", "CODIS_DASHBOARD_", "KIBIKV_PROXY_ADMIN_", "CODIS_PROXY_ADMIN_")
    bypass = ("no_proxy", "NO_PROXY")
    saved = {k: v for k, v in os.environ.items() if k in bypass or (k.startswith(prefixes) and k != "ETCD_BIN")}
    try:
        for key in saved:
            del os.environ[key]
        for key in bypass:
            original = saved.get(key) or saved.get(key.swapcase())
            os.environ[key] = ",".join(filter(None, (original, "127.0.0.1", "localhost")))
        yield
    finally:
        for key in bypass:
            os.environ.pop(key, None)
        os.environ.update(saved)


def build_parser():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo")
    parser.add_argument("--profile", choices=PROFILES, help="default: all profiles, including TLS backend")
    parser.add_argument("--etcd-bin", help="local etcd 3.7.x binary or directory")
    parser.add_argument("--tls-server", default=os.getenv("KIBIKV_TEST_TLS_SERVER"),
                        help="TLS-enabled Valkey 9.2.2 binary for the tls profile")
    parser.add_argument("--output", help="JSON evidence path")
    vlib.add_case_selection(parser, CASES)
    return parser


def selected(args):
    for profile, modules in PROFILES.items():
        if args.profile and profile != args.profile:
            continue
        for module in modules:
            cases = [(name, fn) for name, fn in module.CASES
                     if (not args.only or name in args.only) and name not in args.skip]
            if cases:
                yield module, cases


def execute(args, repo, evidence):
    groups = list(selected(args))
    if not groups:
        raise vlib.ValidationError("no cases left to run")
    etcd_bin = vlib.find_etcd_binary(args.etcd_bin, repo)
    for module, cases in groups:
        reason = None
        if not etcd_bin:
            reason = "local etcd 3.7.x required"
        elif getattr(module, "NEEDS_OPENSSL", False) and not shutil.which("openssl"):
            reason = "openssl required to issue temporary loopback certificates"
        elif getattr(module, "NEEDS_TLS_SERVER", False) and (
                not args.tls_server or not Path(args.tls_server).is_file() or not os.access(args.tls_server, os.X_OK)):
            reason = "provide --tls-server or KIBIKV_TEST_TLS_SERVER built with BUILD_TLS=yes"
        if reason:
            for name, fn in cases:
                with evidence.case(name, fn.__doc__) as case:
                    case.blocked(reason)
            continue
        start = len(evidence.cases)
        try:
            with Lab(repo, etcd_bin) as lab:
                lab.tls_server = args.tls_server
                module.prepare(lab)
                for name, fn in cases:
                    with evidence.case(name, fn.__doc__) as case:
                        case.set(product=lab.product)
                        fn(lab, case)
            evidence.note("已核实清理和端口释放 " + ", ".join(lab.released))
        except Exception as err:
            completed = len(evidence.cases) - start
            if completed == len(cases):
                evidence.cases[-1].fail(f"teardown: {err}")
            else:
                for name, fn in cases[completed:]:
                    with evidence.case(name, fn.__doc__) as case:
                        case.fail(f"setup: {err}")


def main(argv=None):
    args = build_parser().parse_args(argv)
    repo = vlib.find_repo(args.repo)
    evidence = vlib.Evidence(SCRIPT, args.profile or "operations", __doc__).attach_repo(repo)
    run_id = vlib.new_run_id() + "-" + secrets.token_hex(4)
    output = args.output or repo / ".runtime" / "realmachine" / f"operations-{run_id}.json"
    with local_environment():
        return vlib.main_guard(evidence, lambda: execute(args, repo, evidence), output)


if __name__ == "__main__":
    sys.exit(main())

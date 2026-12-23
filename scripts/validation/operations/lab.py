"""运维专项的单机隔离环境。所有地址、产品和生命周期均由当前进程创建。"""

import contextlib
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import secrets
import shutil
import sys
import tempfile
import threading
import time
from urllib.parse import urlencode

import vlib

HOST = "127.0.0.1"


def require(condition, reason):
    if not condition:
        raise vlib.ValidationError(reason)


def equal(actual, expected, label):
    if actual != expected:
        raise vlib.ValidationError(f"{label}: expected {str(expected)[:160]}, got {str(actual)[:240]}")


def wait(label, probe, timeout=30, interval=0.2):
    """只重试尚未就绪的状态，接口错误、非法回执和断言失败直接上报。"""
    until = time.monotonic() + timeout
    while True:
        value = probe()
        if value:
            return value
        if time.monotonic() >= until:
            raise vlib.ValidationError(f"timeout waiting for {label} after {timeout}s")
        time.sleep(interval)


def redis_error(client, text, *args):
    try:
        client.cmd(*args)
    except vlib.RedisError as err:
        require(text.lower() in str(err).lower(), f"{args[0]}: unexpected error {err}")
        return
    raise vlib.ValidationError(f"{args[0]} should have failed with {text}")


def connect(node, timeout=5):
    return vlib.Resp(node["host"], node["port"], timeout=timeout, tls_context=node.get("tls_context"))


def command(node, *args):
    with connect(node) as client:
        return client.cmd(*args)


def info(node, section):
    return dict(line.split(":", 1) for line in command(node, "INFO", section).splitlines() if ":" in line)


def private_json(path, obj):
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w") as out:
        json.dump(obj, out)


class Lab(contextlib.ExitStack):
    def __init__(self, repo, etcd_bin):
        super().__init__()
        self.repo = Path(repo)
        self.bin = self.repo / "bin"
        self.etcd_bin = etcd_bin
        self.product = "kibikv-ops-" + secrets.token_hex(6)
        parent = self.repo / ".runtime" / "realmachine"
        parent.mkdir(parents=True, exist_ok=True)
        self.root = Path(tempfile.mkdtemp(prefix=self.product + "-", dir=parent))
        self.path = self.root / "cluster" / "cluster.json"
        self.clean = True
        self.released = []
        self.callback(self._remove)

    def _remove(self):
        if self.clean:
            shutil.rmtree(self.root)
        else:
            vlib.log(f"cleanup incomplete, retained private directory {self.root}")

    def setup(self, *, dashboard=None, proxy=None, flags=(), dashboard_lines=()):
        args = ["--workdir", self.path.parent, "--product", self.product, *flags]
        if self.etcd_bin:
            args.extend(["--etcd-bin", self.etcd_bin])
        for component, values in (("dashboard", dashboard), ("proxy", proxy)):
            for key, value in (values or {}).items():
                args.extend([f"--{component}-extra", f"{key} = {json.dumps(value)}"])
        for line in dashboard_lines:
            args.extend(["--dashboard-extra", line])
        self.callback(self._teardown)
        self._env_script("setup_cluster", args)
        self.cluster = vlib.load_cluster(self.path)
        equal(self.cluster["status"], "ready", "isolated cluster")
        equal(self.cluster["coordinator"]["mode"], "local", "etcd mode")
        self.groups = self.cluster["groups"]
        self.proxies = self.cluster["proxies"]
        self.dashboard = self.cluster["dashboard"]
        vlib.log(f"isolated product {self.product}, dashboard {self.dashboard['addr']}")
        return self

    def _env_script(self, name, args):
        script = self.repo / "scripts" / "validation" / "env" / (name + ".py")
        result = vlib.run([sys.executable, "-B", script, *args], cwd=self.repo, timeout=360, check=False)
        if result["returncode"]:
            detail = (result["stdout"] + result["stderr"]).strip().splitlines()
            raise vlib.ValidationError(f"{name}: " + " ".join(detail[-3:])[:800])

    def _teardown(self):
        try:
            if not self.path.exists():
                require(not hasattr(self, "cluster") and not self.path.parent.exists(),
                        "missing manifest, cannot verify cleanup")
                return
            output = self.root / "cluster.cleanup.json"
            self._env_script("teardown_cluster", ["--cluster", self.path, "--output", output])
            report = vlib.load_cluster(output)
            equal(report.get("cluster"), str(self.path), "cleanup manifest")
            equal(report.get("errors"), [], "cleanup errors")
            require(report.get("ports_released") is True and report.get("workdir_removed") is True
                    and not self.path.parent.exists(), "incomplete cleanup")
            self.released.append(self.product)
        except BaseException:
            self.clean = False
            raise

    def nested(self):
        child = self.enter_context(Lab(self.repo, self.etcd_bin))
        child.released = self.released
        return child

    def receiver(self, handler):
        server = self.enter_context(ThreadingHTTPServer((HOST, 0), handler))
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.callback(thread.join)
        self.callback(server.shutdown)
        return f"http://{HOST}:{server.server_port}"

    def start(self, name, argv, *, env=None):
        proc = vlib.ManagedProcess(name, argv, self.repo, self.root / (name + ".log")).start(env=env)
        self.callback(self._stop, proc)
        return proc

    def replace(self, component, values, *, index=0, env=None, binary=None):
        """仅重启本轮持有的进程。就绪检查由调用方按新端口的认证方式执行。"""
        if component == "dashboard":
            entry = self.dashboard
            args = [self.bin / "kibikv-dashboard", "-c", entry["conf"],
                    *self.cluster["coordinator"]["connection_args"]]
        elif component == "proxy":
            entry = self.proxies[index]
            args = vlib.proxy_start_command(self.cluster, index, self.repo)
            if binary:
                args[0] = binary
        else:
            raise vlib.ValidationError("unknown component")
        guards = vlib.component_guards(component, "-c " + entry["conf"])
        result = vlib.stop_pid(entry["pid"], component, expect_prefix=guards)
        equal(result["status"], "stopped", component)
        vlib.rewrite_toml(entry["conf"], set_values=values)
        proc = self.start(component + "-" + str(index), args, env=env)
        entry.update(pid=proc.pid, command=" ".join(map(str, args)))
        vlib.save_cluster(self.cluster, self.path)
        port = entry.get("admin_port", entry["port"])
        wait(component, lambda: vlib.port_is_open(port) or not proc.is_running(), timeout=30)
        require(proc.is_running(), f"{component} exited before opening its admin port")
        return proc

    def _stop(self, proc):
        result = proc.stop()
        if result["status"] not in ("stopped", "not_running") or proc.is_running():
            self.clean = False
            raise vlib.ValidationError(f"failed to stop {proc.name} pid {proc.pid}")

    def server(self, name, *, binary=None, extra=(), sentinel=False, tls_context=None):
        directory = self.root / name
        directory.mkdir()
        port = vlib.free_port()
        conf = directory / "valkey.conf"
        listen = 0 if tls_context else port
        if tls_context:
            extra = [*extra, f"tls-port {port}"]
        if sentinel:
            # 从发布模板启动，保留上游指令解析和可写配置重写的真实约束。
            sample = (self.repo / "config" / "sentinel.conf").read_text()
            conf.write_text(sample + "\n" + "\n".join([
                f"port {listen}", f"bind {HOST}", "set-proc-title no",
                f'dir "{directory}"', f'pidfile "{directory}/sentinel.pid"', *extra,
            ]) + "\n")
        else:
            vlib.render_redis_conf(conf, listen, directory, extra=extra)
        binary = vlib.require_valkey_server(binary or self.bin / "kibikv-server")
        proc = self.start(name, [binary, conf] + (["--sentinel"] if sentinel else []))
        wait(name, lambda: vlib.port_is_open(port) or not proc.is_running(), timeout=10)
        require(proc.is_running(), f"{name} exited during startup")
        node = dict(host=HOST, port=port, addr=f"{HOST}:{port}", conf=str(conf), dir=str(directory),
                    tls_context=tls_context)
        equal(command(node, "PING"), "PONG", name)
        if sentinel:
            equal(command(node, "SENTINEL", "MASTERS"), [], "no sample primary before registration")
        return node

    def api(self, path, body=None, *, suffix="", query=None, expected_error=None, timeout=30):
        url = "/api/topom/" + path + "/{xauth}" + suffix
        if query:
            url += "?" + urlencode(query)
        code, data = vlib.topom_json(self.cluster, "GET" if body is None else "PUT", url, body, timeout)
        # 业务拒绝共用 HTTP 800，须区分预期拒绝与连接异常、无权限或其他校验错误。
        status = 200 if expected_error is None else 800
        if code != status or (expected_error is not None and expected_error not in vlib.cause_text(data)):
            raise vlib.ValidationError(f"{path}: expected HTTP {status} {expected_error or ''}, "
                                       f"got {code} {vlib.cause_text(data)[:250]}")
        return data

    def admin(self, *args):
        return vlib.admin_cmd(self.repo, self.dashboard["port"], *args)

    def master(self, gid=1):
        return self.groups[gid - 1]["servers"][0]

    def keys(self, prefix, slots=(0, 512)):
        keys = {}
        with connect(self.master()) as client:
            for offset in range(0, 65536, 256):
                batch = [f"{prefix}:{n}" for n in range(offset, offset + 256)]
                for key, slot in zip(batch, client.cmd("SLOTSHASHKEY", *batch)):
                    if slot in slots:
                        keys[slot] = key
                if len(keys) == len(slots):
                    return [keys[slot] for slot in slots]
        raise vlib.ValidationError("could not locate all requested slots")

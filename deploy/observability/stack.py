#!/usr/bin/env python3
"""管理 Apple Silicon Mac 上隔离的 KibiKV 开发观测环境。"""

import argparse
import fcntl
import json
import os
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import time

from packages import ROOT, RUNTIME, download, executable, home
from smoke import request, verify


# 首个端口用于健康检查。启动时先准备存储，停止时先让 Collector 刷出批次。
SERVICES = {
    "metrics": ((8428,), "/health"),
    "logs": ((9428,), "/health"),
    "traces": ((10428,), "/health"),
    "collector": ((13133, 4317, 4318), "/"),
    "grafana": ((3000,), "/api/health"),
}
PASSWORD = RUNTIME / "grafana-admin-password"


def command(name):
    binary = str(executable(name))
    if name == "collector":
        return [binary, "--config", str(ROOT / "otelcol.yaml")]
    if name == "grafana":
        return [binary, "server", "--homepath", str(home(name))]
    args = [binary, f"-httpListenAddr=127.0.0.1:{SERVICES[name][0][0]}",
            f"-storageDataPath={RUNTIME / 'data' / name}", "-retentionPeriod=2d",
            "-memory.allowedBytes=128MiB"]
    # 按库清理旧的日分区。VictoriaMetrics 不支持这个参数。
    if name in ("logs", "traces"):
        args.append("-retention.maxDiskSpaceUsageBytes=5GB")
    return args


def environment(name):
    # 不继承宿主的代理、云凭据、GF_* 和 OTEL_* 配置。
    env = {"HOME": str(RUNTIME), "PATH": "/usr/bin:/bin", "GOMAXPROCS": "2"}
    if name == "grafana":
        provisioning = RUNTIME / "provisioning"
        for section in ("datasources", "dashboards", "plugins", "alerting"):
            (provisioning / section).mkdir(parents=True, exist_ok=True)
        shutil.copyfile(ROOT / "provisioning/datasources/local.yaml", provisioning / "datasources/local.yaml")
        if not PASSWORD.exists():
            with PASSWORD.open("x") as f:
                f.write(secrets.token_urlsafe(24) + "\n")
        env.update(
            GF_SERVER_HTTP_ADDR="127.0.0.1",
            GF_SERVER_HTTP_PORT="3000",
            GF_PATHS_DATA=str(RUNTIME / "data/grafana"),
            GF_PATHS_LOGS=str(RUNTIME / "logs"),
            GF_PATHS_PLUGINS=str(home("logs-plugin")),
            GF_PATHS_PROVISIONING=str(provisioning),
            GF_SECURITY_ADMIN_PASSWORD=PASSWORD.read_text().strip(),
            GF_ANALYTICS_REPORTING_ENABLED="false",
            GF_ANALYTICS_CHECK_FOR_UPDATES="false",
            GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES="false",
            GF_NEWS_NEWS_FEED_ENABLED="false",
            GF_PLUGINS_PREINSTALL_DISABLED="true",
            GF_PLUGINS_PUBLIC_KEY_RETRIEVAL_DISABLED="true",
            GF_LOG_MODE="console",
        )
    return env


def pid_file(name):
    return RUNTIME / f"{name}.json"


def identity(name, pid):
    # PID 复用时拒绝操作。仅匹配本目录下的完整命令行和进程启动时间。
    if type(pid) is not int or not 1 < pid < 2**31:
        raise RuntimeError(f"{name} 的 PID 无效")
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return None
    result = subprocess.run(["/bin/ps", "-ww", "-p", str(pid), "-o", "stat=,lstart=,command="],
                            env={"LC_ALL": "C"}, capture_output=True, text=True, timeout=5)
    fields = result.stdout.strip().split(None, 6)
    if not fields:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return None
    if fields and fields[0].startswith("Z"):
        return None
    if len(fields) != 7 or fields[6] != " ".join(command(name)):
        raise RuntimeError(f"{name} PID {pid} 无法核对命令，未操作该进程，请检查 {pid_file(name)}")
    return {"pid": pid, "started": " ".join(fields[1:6])}


def running(name):
    path = pid_file(name)
    if not path.exists():
        return None
    saved = json.loads(path.read_text())
    if not isinstance(saved, dict) or "pid" not in saved:
        raise RuntimeError(f"无效的进程记录 {path}")
    current = identity(name, saved["pid"])
    if current is None:
        return None
    if saved != current:
        raise RuntimeError(f"{name} PID 已被复用，请检查 {path}")
    return saved["pid"]


def healthy(name):
    ports, path = SERVICES[name]
    try:
        request(ports[0], path, timeout=1)
        for port in ports[1:]:
            with socket.create_connection(("127.0.0.1", port), timeout=1):
                pass
        return True
    except OSError:
        return False


def preflight():
    missing = []
    for name, (ports, _) in SERVICES.items():
        if running(name):
            if not healthy(name):
                raise RuntimeError(f"{name} 已运行但未就绪，请检查 {RUNTIME}/logs/{name}.log")
            continue
        for port in ports:
            with socket.socket() as sock:
                try:
                    sock.bind(("127.0.0.1", port))
                except OSError as err:
                    raise RuntimeError(f"{name} 无法使用 127.0.0.1:{port}，{err}") from err
        missing.append(name)
    return missing


def launch(name):
    log = RUNTIME / "logs" / (name + ".log")
    with log.open("ab") as out:
        proc = subprocess.Popen(command(name), cwd=RUNTIME, env=environment(name),
                                start_new_session=True, stdin=subprocess.DEVNULL,
                                stdout=out, stderr=subprocess.STDOUT)
    try:
        record = identity(name, proc.pid)
        if record is None:
            raise RuntimeError(f"{name} 提前退出，查看 {log}")
        pid_file(name).write_text(json.dumps(record))
        deadline = time.monotonic() + 45
        while proc.poll() is None and time.monotonic() < deadline:
            if healthy(name) and proc.poll() is None:
                print(f"{name} 就绪，PID {proc.pid}", flush=True)
                return
            time.sleep(0.25)
        raise RuntimeError(f"{name} 启动失败，查看 {log}")
    except BaseException:
        # 此处仍持有未回收的直接子进程，失败时不会误停原有服务。
        if proc.poll() is None:
            proc.terminate()
            proc.wait(timeout=15)
        pid_file(name).unlink(missing_ok=True)
        raise


def terminate(name, pid):
    # 发信号前由 running 核验身份。进程退出时 ps 的命令行可能已经消失，
    # 此时只等待，不再比较命令行，也不向同一 PID 追加信号。
    try:
        os.kill(pid, signal.SIGTERM)
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            try:
                if os.waitpid(pid, os.WNOHANG)[0] == pid:
                    return
            except ChildProcessError:
                os.kill(pid, 0)
            time.sleep(0.1)
    except ProcessLookupError:
        return
    raise RuntimeError(f"{name} 停止超时，保留 PID 记录")


def stop(names):
    errors = []
    for name in reversed(names):
        try:
            pid = running(name)
            if pid:
                terminate(name, pid)
                print(f"{name} 已停止")
            pid_file(name).unlink(missing_ok=True)
        except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as err:
            errors.append(str(err))
    if errors:
        raise RuntimeError("\n".join(errors))


def start():
    download()
    missing = preflight()
    for directory in ("logs", "data"):
        (RUNTIME / directory).mkdir(exist_ok=True)
    started = []
    try:
        for name in missing:
            launch(name)
            started.append(name)
    except BaseException:
        stop(started)
        raise
    print("OTLP gRPC 127.0.0.1:4317，HTTP http://127.0.0.1:4318")
    print(f"Grafana http://127.0.0.1:3000，用户 admin，初始密码见 {PASSWORD}")


def status():
    ready = True
    for name, (ports, _) in SERVICES.items():
        pid = running(name)
        ok = bool(pid) and healthy(name)
        ready = ready and ok
        state = "就绪" if ok else ("未就绪" if pid else "已停止")
        print(f"{name:<10} {state}  PID {pid or '-'}  端口 {', '.join(map(str, ports))}")
    return ready


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("download", "start", "status", "verify", "stop"))
    action = parser.parse_args().action
    os.umask(0o077)
    RUNTIME.mkdir(mode=0o700, exist_ok=True)
    with (RUNTIME / "stack.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("另一个观测脚本正在执行") from None
        if action == "download":
            download()
        elif action == "start":
            start()
        elif action == "stop":
            stop(list(SERVICES))
        elif not status():
            return 1
        elif action == "verify":
            verify(os.environ.get("KIBIKV_GRAFANA_PASSWORD") or PASSWORD.read_text().strip())
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as exc:
        sys.exit(f"错误：{exc}")

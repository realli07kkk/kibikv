"""固定的 macOS ARM64 发布包。仅在校验官方摘要后解包。"""

import hashlib
import platform
import subprocess
import tempfile
import time
from pathlib import Path


ROOT = Path(__file__).resolve().parent
RUNTIME = ROOT / ".runtime"

# GitHub release 的资产摘要，Grafana OSS 下载页与 Grafana 插件目录。
PACKAGES = {
    "metrics": (
        "https://github.com/VictoriaMetrics/VictoriaMetrics/releases/download/"
        "v1.159.0/victoria-metrics-darwin-arm64-v1.159.0.tar.gz",
        "28b051ce15d757c5f51777ce8def711f203446ea10d907586ca956ee3057004c",
        "victoria-metrics-prod",
    ),
    "logs": (
        "https://github.com/VictoriaMetrics/VictoriaLogs/releases/download/"
        "v1.56.0/victoria-logs-darwin-arm64-v1.56.0.tar.gz",
        "ca7c91900283cc90fd8c0fdec1fd10db28bb69ba3886ec2aa4df859c71ce14ff",
        "victoria-logs-prod",
    ),
    "traces": (
        "https://github.com/VictoriaMetrics/VictoriaTraces/releases/download/"
        "v0.13.0/victoria-traces-darwin-arm64-v0.13.0.tar.gz",
        "b0553e27fa77d979ab14032a3463dab5464776883cfb0bdc61fd071db93b8650",
        "victoria-traces-prod",
    ),
    "collector": (
        "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/"
        "v0.167.0/otelcol-contrib_0.167.0_darwin_arm64.tar.gz",
        "0b4da1f3a069c99d4c065ddead9247c8a10a85c10879b439231ff4057db1b798",
        "otelcol-contrib",
    ),
    "grafana": (
        "https://dl.grafana.com/grafana/release/13.4.0/grafana_13.4.0_47910217634_darwin_arm64.tar.gz",
        "254f19bbc0fd3ec8a6b120ae5e5225d3f553b73e3741f1effe825e7b0d6afcf5",
        "bin/grafana",
    ),
    "logs-plugin": (
        "https://github.com/VictoriaMetrics/victorialogs-datasource/releases/download/"
        "v0.36.1/victoriametrics-logs-datasource-v0.36.1.zip",
        "f2eb7cc22d034009448ea6a97e715391dabcbd54b146ebf110d3ba2322396bfa",
        "victoriametrics-logs-datasource/plugin.json",
    ),
}


def home(name):
    return RUNTIME / "packages" / (name + "-" + PACKAGES[name][1][:12])


def executable(name):
    return home(name) / PACKAGES[name][2]


def sha256(path):
    checksum = hashlib.sha256()
    with path.open("rb") as src:
        for block in iter(lambda: src.read(1024 * 1024), b""):
            checksum.update(block)
    return checksum.hexdigest()


def archive(url, digest):
    dest = RUNTIME / "downloads" / url.rsplit("/", 1)[1]
    dest.parent.mkdir(parents=True, exist_ok=True)
    if dest.is_file() and sha256(dest) == digest:
        return dest
    print("下载", dest.name, flush=True)
    partial = dest.with_name(dest.name + ".part")
    # 长下载遇到断流或 TLS 握手失败时按实际文件长度续传，不重试证书错误。
    args = ["/usr/bin/curl", "-q", "-fSL", "--proto", "=https",
            "--connect-timeout", "15", "--speed-time", "45", "--speed-limit", "1024"]
    for attempt in range(4):
        resume = partial.is_file() and partial.stat().st_size > 0
        options = ["-C", "-"] if resume else []
        result = subprocess.run(args + options + ["-o", str(partial), url])
        if result.returncode == 0:
            break
        if result.returncode in (33, 36) and resume:
            partial.unlink()
        elif result.returncode not in (6, 7, 18, 28, 35, 52, 55, 56, 92):
            break
        if attempt < 3:
            time.sleep(2 ** attempt)
    if result.returncode:
        result.check_returncode()
    if sha256(partial) != digest:
        partial.unlink()
        raise RuntimeError(f"{dest.name} 的 SHA-256 不匹配，已拒绝解包")
    partial.replace(dest)
    return dest


def install(name):
    url, digest, entry = PACKAGES[name]
    dest = home(name)
    if dest.exists():
        if executable(name).is_file():
            return
        raise RuntimeError(f"{dest} 不完整，请先停止服务并移走该目录，再执行 download")
    src = archive(url, digest)
    dest.parent.mkdir(parents=True, exist_ok=True)
    # 系统 bsdtar 同时支持官方 tar.gz 和插件 zip。先验证包结构，再原子发布。
    with tempfile.TemporaryDirectory(dir=dest.parent) as tmp:
        staging = Path(tmp) / "unpack"
        staging.mkdir()
        cmd = ["/usr/bin/tar", "-xf", str(src), "-C", str(staging)]
        if name == "grafana":
            cmd.append("--strip-components=1")
        subprocess.run(cmd, check=True)
        binary = staging / entry
        if not binary.is_file() or binary.is_symlink():
            raise RuntimeError(f"{src.name} 未包含预期文件 {entry}")
        if name != "logs-plugin":
            binary.chmod(0o700)
        staging.rename(dest)
    print("已安装", src.name, flush=True)


def download():
    if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
        raise RuntimeError("本脚本的固定发布包适用于 Apple Silicon Mac，请使用原生 arm64 Python 3")
    for name in PACKAGES:
        install(name)

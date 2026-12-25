#!/usr/bin/env python3

import argparse
import json
import os
import re
import stat
import tempfile

template_root = "../../templates"
generate_root = "../../root"

def readfile(path, name):
    file = os.path.join(path, name)
    with open(file) as f:
        return f.read()


def generate(path, name, content):
    if path != "":
        os.makedirs(path, exist_ok=True)
    file = os.path.join(path, name)
    print("Generate: {}".format(os.path.abspath(file)))
    if name.endswith(".toml"):
        # 示例也可能含集群口令。先写私有临时文件，再替换旧配置。
        fd, tmp = tempfile.mkstemp(dir=path)
        try:
            with os.fdopen(fd, "w") as out:
                out.write(content)
            os.replace(tmp, file)
        except Exception:
            os.unlink(tmp)
            raise
        return
    with open(file, 'w+') as f:
        f.write(content)


def render_service(base, role, port, profile, options):
    directory = os.path.join(options["ETC_PATH"], options["INSTANCE"])
    options["CONFIG_FILE"] = os.path.join(directory, role + ".toml")
    options["PREFLIGHT"] = ""
    options["ETCD_ARG"] = ""
    if profile == "development":
        template = readfile(template_root, role + ".toml.template")
        generate(base, role + ".toml", template.format(**options))
    else:
        # 正式配置和身份文件由部署方在目标机管理。切回开发示例也不能覆盖它们。
        options["CONFIG_FILE"] = os.path.join(directory, role + ".protected.toml")
        # 仅指定连接文件的位置。Proxy 是否读取它由目标机的 protected TOML 决定。
        options["ETCD_ARG"] = " --etcd-config=" + os.path.join(directory, "etcd.toml")
        options["PREFLIGHT"] = (
            f"EnvironmentFile={directory}/{role}.env\n"
            f"ExecStartPre={options['BIN_PATH']}/kibikv-admin --deployment-preflight={profile} "
            f"--product={options['PRODUCT_NAME']} --{role}-config={options['CONFIG_FILE']}"
            f"{options['ETCD_ARG']}\n"
        )
    unit = readfile(template_root, role + ".service.template")
    generate(base, f"kibikv_{role}_{port}.service", unit.format(**options))


def generate_bash(path, name, content):
    content = "#!/usr/bin/env bash\n\nset -e\n\n" + content.rstrip() + "\n"
    generate(path, name, content)
    file = os.path.join(path, name)
    os.chmod(file, os.stat(file).st_mode | stat.S_IEXEC)


def symlink(src, dst):
    try:
        os.remove(dst)
    except OSError:
        pass
    os.symlink(src, dst)


class Coordinator:
    def __init__(self, config):
        self.name = config.get("name", "etcd")
        self.addr = config.get("addr", "http://127.0.0.1:2379")


class Core():
    def __init__(self, product, config):
        self.product = product
        self.env = product.env
        self.admin_addr = config.get("admin_addr", "")

        self.sentinel_quorum = config.get("sentinel_quorum", 2)
        self.sentinel_down_after = config.get("sentinel_down_after", "30s")
        self.coordinator = Coordinator(config.get("coordinator", {}))

        if self.admin_addr == "":
            raise Exception("core.admin_addr not found")
        if self.coordinator.name != "etcd":
            raise Exception("coordinator.name must be etcd, the only supported coordinator")
        if self.coordinator.addr == "":
            raise Exception("coordinator.addr not found or empty")

        self.admin_port = self.admin_addr.rsplit(':', 1)[1]

    def render(self, proxylist):
        kwargs = {
            'PRODUCT_NAME': self.product.name,
            'PRODUCT_AUTH': self.product.auth,
            'COORDINATOR_NAME': self.coordinator.name,
            'COORDINATOR_ADDR': self.coordinator.addr,
            'ADMIN_ADDR': self.admin_addr,
            'ADMIN_PORT': self.admin_port,
            'SENTINEL_QUORUM': self.sentinel_quorum,
            'SENTINEL_DOWN_AFTER': self.sentinel_down_after,
            'BIN_PATH': self.env.bin_path,
            'ETC_PATH': self.env.etc_path,
            'LOG_PATH': self.env.log_path,
        }
        base = os.path.join(generate_root, self.env.etc_path.lstrip('/'), self.admin_addr.replace(':', '_'))

        kwargs["INSTANCE"] = os.path.basename(base)
        render_service(base, "core", self.admin_port, self.product.profile, kwargs)

        admin = os.path.join(self.env.bin_path, "kibikv-admin")
        generate_bash(base, "core_admin", "{} --core={} \"$@\"".format(admin, self.admin_addr))

        scripts = 'd=1\n'
        for p in proxylist:
            scripts += "sleep $d; {} --core={} --online-proxy --addr={}".format(admin, self.admin_addr, p.admin_addr)
            scripts += "\n"
        generate_bash(base, "foreach_proxy_online", scripts)

        scripts = 'd=1\n'
        for p in proxylist:
            scripts += "sleep $d; {} --core={} --reinit-proxy --addr={}".format(admin, self.admin_addr, p.admin_addr)
            scripts += "\n"
        generate_bash(base, "foreach_proxy_reinit", scripts)

        scripts = 'd=1\n'
        for p in proxylist:
            scripts += "sleep $d; {} --proxy={} \"$@\"".format(admin, p.admin_addr)
            scripts += "\n"
        generate_bash(base, "foreach_proxy", scripts)

        cwd = os.getcwd()
        os.chdir(os.path.join(base, ".."))
        symlink(self.admin_addr.replace(':', '_'), self.product.name)
        os.chdir(cwd)


class Template:
    def __init__(self, config):
        self.min_cpu = config.get("min_cpu", 4)
        self.max_cpu = config.get("max_cpu", 0)
        self.max_clients = config.get("max_clients", 10000)
        self.max_pipeline = config.get("max_pipeline", 1024)
        self.log_level = config.get("log_level", "INFO")
        self.etcd_register_online = "true" if config.get("etcd_register_online", False) else "false"


class Proxy():
    def __init__(self, product, template, config):
        self.product = product
        self.env = product.env
        self.template = template
        self.datacenter = config.get("datacenter", "")
        self.admin_addr = config.get("admin_addr", "")
        self.proxy_addr = config.get("proxy_addr", "")

        if self.admin_addr == "":
            raise Exception("proxy.admin_addr not found")
        if self.proxy_addr == "":
            raise Exception("proxy.proxy_addr not found")

        self.proxy_port = self.proxy_addr.rsplit(':', 1)[1]

    def render(self):
        kwargs = {
            'PRODUCT_NAME': self.product.name,
            'PRODUCT_AUTH': self.product.auth,
            'ADMIN_ADDR': self.admin_addr,
            'PROXY_ADDR': self.proxy_addr,
            'PROXY_PORT': self.proxy_port,
            'DATACENTER': self.datacenter,
            'MAX_CLIENTS': self.template.max_clients,
            'MAX_PIPELINE': self.template.max_pipeline,
            'ETCD_REGISTER_ONLINE': self.template.etcd_register_online,
            'MIN_CPU': self.template.min_cpu,
            'MAX_CPU': self.template.max_cpu,
            'LOG_LEVEL': self.template.log_level,
            'BIN_PATH': self.env.bin_path,
            'ETC_PATH': self.env.etc_path,
            'LOG_PATH': self.env.log_path,
        }
        base = os.path.join(generate_root, self.env.etc_path.lstrip('/'), self.proxy_addr.replace(':', '_'))

        kwargs["INSTANCE"] = os.path.basename(base)
        render_service(base, "proxy", self.proxy_port, self.product.profile, kwargs)

        admin = os.path.join(self.env.bin_path, "kibikv-admin")
        generate_bash(base, "proxy_admin", "{} --proxy={} \"$@\"".format(admin, self.admin_addr))


class Env:
    def __init__(self, config):
        self.bin_path = os.path.abspath(config.get("bin_path", "/opt/kibikv/bin"))
        self.etc_path = os.path.abspath(config.get("etc_path", "/opt/kibikv/etc"))
        self.log_path = os.path.abspath(config.get("log_path", "/opt/kibikv/log"))
        self.log_level = config.get("log_level", "INFO").upper()


class Product:
    def __init__(self, config):
        self.name = config.get("product_name", "")
        self.auth = config.get("product_auth", "")
        self.profile = config.get("deployment_profile", "development")

        if self.name == "":
            raise Exception("product_name not found")
        if self.profile not in ("development", "staging", "production"):
            raise ValueError("invalid deployment_profile")
        if self.profile != "development":
            if self.auth:
                raise ValueError("product_auth belongs in the protected TOML on the service host")
            if not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.-]*", self.name):
                raise ValueError("invalid product_name")

        self.env = Env(config.get("env", {}))
        if "core" in config and "dashboard" in config and config["core"] != config["dashboard"]:
            raise ValueError("conflicting core and dashboard configuration")
        self.core = Core(self, config.get("core", config.get("dashboard", {})))

        self.proxylist = []
        if "proxy" in config:
            template = Template(config.get("proxy", {}))
            for p in config.get("instance", []):
                self.proxylist.append(Proxy(self, template, p))
        self.proxylist.sort(key=lambda p: p.datacenter + "|" + p.proxy_addr)

    def render(self):
        self.core.render(self.proxylist)
        for p in self.proxylist:
            p.render()


def render_managed(manifest, output):
    # 每个节点一个单元。身份、证书、凭据和清单仍由部署方在目标机提供。
    with open(manifest, encoding="utf-8") as f:
        m = json.load(f)
    node = m.get("core_node_id", "")
    clusters = m.get("clusters", [])
    directory = m.get("cluster_directory", "")
    nodes = m.get("core_nodes")
    if (not isinstance(node, str) or not re.fullmatch(r"[a-zA-Z0-9_][a-zA-Z0-9_.-]*", node)
            or not isinstance(nodes, dict) or node not in nodes or not nodes[node] or not m.get("admin_addr")):
        raise ValueError("managed Core requires a registered node and admin_addr")
    if not isinstance(m.get("rebalance_masters", False), bool):
        raise ValueError("rebalance_masters must be a boolean")

    # 可以异机渲染，目录属主、私有权限和实际内容由目标机上的 Core 再核对。
    if (not isinstance(directory, str) or directory and
            (not directory.startswith("/") or directory.startswith("//") or directory == "/"
             or os.path.normpath(directory) != directory or "\x00" in directory or len(nodes) < 2)):
        raise ValueError("expected an absolute cluster_directory and registered candidates")
    if not isinstance(clusters, list) or not (clusters or directory):
        raise ValueError("managed Core requires clusters or cluster_directory")
    for spec in clusters:
        if (not isinstance(spec, dict) or spec.get("mode") != "ManagedLease"
                or not isinstance(spec.get("core_ha"), dict)
                or spec["core_ha"].get("failover_mode", "off") not in ("off", "observe")):
            raise ValueError("managed deployment requires ManagedLease with off or observe")
        ha = spec["core_ha"]
        moves = ha.get("online_slot_moves", False)
        if not isinstance(moves, bool) or moves and ha.get("metadata_writes") is not True:
            raise ValueError("online_slot_moves requires metadata_writes")
    unit = readfile(os.path.join(os.path.dirname(__file__), "templates"), "managed-core.service.template")
    generate(output, f"kibikv_core_{node}.service", unit.format(NODE=node))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--managed-core", metavar="MANIFEST")
    parser.add_argument("--output-dir")
    args = parser.parse_args()
    if args.managed_core or args.output_dir:
        if not args.managed_core or not args.output_dir:
            parser.error("--managed-core and --output-dir must be used together")
        return render_managed(args.managed_core, args.output_dir)
    with open("config.json") as f:
        config = json.load(f)
    with open("instance.json") as f:
        config["instance"] = json.load(f)
    Product(config).render()


if __name__ == "__main__":
    main()

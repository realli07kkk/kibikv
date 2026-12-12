#!/usr/bin/env python3

from server import *
from sentinel import *
from dashboard import *
from proxy import *
from fe import *


def kibikv_admin_dashboard(admin_port, args=None):
    command = "kibikv-admin --dashboard 127.0.0.1:{}".format(admin_port)
    if args is not None:
        command += " " + args
    return do_command(command)


def kibikv_admin_proxy(admin_port, args=None):
    command = "kibikv-admin --proxy 127.0.0.1:{}".format(admin_port)
    if args is not None:
        command += " " + args
    return do_command(command)

if __name__ == "__main__":
    children = []
    atexit.register(kill_all, children)

    product_name = "kibikv-demo"
    product_auth = None

    # step 1. kibikv-server & valkey-sentinel

    # kibikv-server [master 2000+i <== following == 3000+i slave]
    for i in range(0, 4):
        children.append(KibiKVServer(2000 + i, requirepass=product_auth))
        children.append(KibiKVServer(3000 + i, 2000 + i, requirepass=product_auth))

    for i in range(0, 5):
        children.append(KibiKVSentinel(20000 + i))

    check_alive(children, 1)
    print("[OK] setup kibikv-server & valkey-sentinel")

    # step 2. setup kibikv-fe & kibikv-dashboard & kibikv-proxy

    children.append(KibiKVFE(8080, "../cmd/fe/assets"))
    children.append(KibiKVDashboard(18080, product_name, product_auth))

    for i in range(0, 4):
        children.append(KibiKVProxy(11080 + i, 19000 + i, product_name, product_auth))

    check_alive(children, 3)
    print("[OK] setup kibikv-fe & kibikv-dashboard & kibikv-proxy")

    # step3: init slot-mappings

    for i in range(0, 4):
        gid = i + 1
        kibikv_admin_dashboard(18080, "--create-group --gid={}".format(gid))
        kibikv_admin_dashboard(18080, "--group-add --gid={} --addr=127.0.0.1:{} --datacenter=localhost".format(gid, 2000+i))
        kibikv_admin_dashboard(18080, "--group-add --gid={} --addr=127.0.0.1:{} --datacenter=localhost".format(gid, 3000+i))
        beg, end = i * 256, (i + 1) * 256 - 1
        kibikv_admin_dashboard(18080, "--slots-assign --beg={} --end={} --gid={} --confirm".format(beg, end, gid))
        kibikv_admin_dashboard(18080, "--resync-group --gid={}".format(gid))

    for i in range(0, 5):
        kibikv_admin_dashboard(18080, "--sentinel-add --addr=127.0.0.1:{}".format(20000+i))

    kibikv_admin_dashboard(18080, "--slot-action --interval=0")
    kibikv_admin_dashboard(18080, "--sentinel-resync")

    check_alive(children, 3)
    print("[OK] done & have fun!!!")

    while True:
        print(datetime.datetime.now())
        time.sleep(5)

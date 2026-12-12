#!/usr/bin/env python3

from utils import *

import atexit
import json
import datetime


class KibiKVFE(Process):

    def __init__(self, port, assets):
        self.port = port

        self.logfile = "fe-{}.log".format(port)
        self.command = "kibikv-fe --etcd http://127.0.0.1:2379 --listen 0.0.0.0:{} --assets-dir={}".format(self.port, assets)
        Process.__init__(self, self.command, self.logfile)

        dict = {"pid": self.proc.pid, "assets": assets}
        print("    >> kibikv.fe = " + json.dumps(dict, sort_keys=True))


if __name__ == "__main__":
    children = []
    atexit.register(kill_all, children)

    children.append(KibiKVFE(8080, "../cmd/fe/assets"))

    check_alive(children, 3)

    while True:
        print(datetime.datetime.now())
        time.sleep(5)

#!/usr/bin/env python3

from utils import *

import atexit
import json
import datetime


class KibiKVConsole(Process):

    def __init__(self, port, assets):
        self.port = port

        self.logfile = "console-{}.log".format(port)
        self.command = "kibikv-console --etcd http://127.0.0.1:2379 --listen 0.0.0.0:{} --assets-dir={}".format(self.port, assets)
        Process.__init__(self, self.command, self.logfile)

        dict = {"pid": self.proc.pid, "assets": assets}
        print("    >> kibikv.console = " + json.dumps(dict, sort_keys=True))


if __name__ == "__main__":
    children = []
    atexit.register(kill_all, children)

    children.append(KibiKVConsole(8080, "../cmd/console/assets"))

    check_alive(children, 3)

    while True:
        print(datetime.datetime.now())
        time.sleep(5)

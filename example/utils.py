#!/usr/bin/env python3

import subprocess
import time
import os


def local_args(command):
    args = command.split()
    if args[0].startswith("kibikv-"):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "../bin")
        current = os.path.join(directory, args[0])
        old = os.path.join(directory, args[0].replace("kibikv-", "codis-", 1))
        args[0] = old if not os.path.lexists(current) and os.path.isfile(old) else current
    return args


class Process:

    def __init__(self, command, logfile=None):
        self.command = command
        if logfile is not None:
            self.logfile = open(logfile, "wb+")
        try:
            args = local_args(self.command)
            if os.path.basename(args[0]) in ("kibikv-server", "codis-server"):
                version = subprocess.check_output([args[0], "--version"], text=True, timeout=5)
                if version.split()[:3] != ["Valkey", "server", "v=9.2.2"]:
                    raise RuntimeError("expected Valkey 9.2.2, run make kibikv-server")
            self.proc = subprocess.Popen(args, stderr=subprocess.STDOUT, stdout=self.logfile)
        except Exception:
            print("run command failed: {}".format(self.command))
            raise

    def is_running(self):
        try:
            self.proc.wait(0)
        except Exception:
            pass
        return self.proc.returncode is None

    def kill(self):
        if self.is_running():
            self.proc.kill()
        if self.logfile is not None:
            self.logfile.close()

    def wait(self):
        self.proc.wait()

    def get_pid(self):
        return self.proc.pid


def kill_all(children=[]):
    for p in children:
        p.kill()


def check_alive(children=[], seconds=0):
    if seconds != 0:
        time.sleep(seconds)
    for p in children:
        if not p.is_running():
            message = "process lost - {}".format(p.command)
            raise Exception(message)


def do_command(command):
    return subprocess.call(local_args(command))


if __name__ != "__main__":
    os.environ["PATH"] += os.pathsep + os.getcwd()
    os.environ["PATH"] += os.pathsep + os.path.abspath(os.path.join(os.getcwd(), "../bin"))


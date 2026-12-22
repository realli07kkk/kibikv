#!/usr/bin/env python3

# 保留原产品目录入口，所有产品使用同一套服务模板和预检规则。
from pathlib import Path
import runpy

runpy.run_path(str(Path(__file__).resolve().parents[2] / "render.py"), run_name="__main__")

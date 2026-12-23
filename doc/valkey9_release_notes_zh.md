# Codis Server 已停用内嵌 Redis 8

> **历史归档 · Valkey 引擎切换期发布说明**　下文保留更名前的名称、路径和当时的验收范围。当前入口见[KibiKV 升级说明](kibikv_rename_migration_zh.md)与[使用教程](tutorial_zh.md)。 后续 Linux 实测见 [ENV-05 9.2.2 的 A0–A8](validation/env05_linux_regression_zh.md#引擎与-slot-迁移)。

2026-12-12 起，仓库只提供 **Valkey 9.2.2** 内嵌引擎。默认构建已在 `4252699b` 切换到 Valkey，本次移除了切换期保留的 Redis 8 源码、构建配方、配置生成和验证步骤。需要查阅旧版实现时可参考清理前的 `35e26dcd`。

## 2026-12-12 安全更新

原目录 `extern/valkey-9.2.1/` 原地合入 [Valkey 9.2.2](https://github.com/valkey-io/valkey/releases/tag/9.2.2) 相对 9.2.1 的上游增量。新版本以 `src/version.h` 和二进制的 `--version` 为准。保留 Codis 1024 个 slot、迁移写围栏和数据恢复记录。构建、测试、部署脚本均要求精确匹配 9.2.2。更新后重新构建并替换全套工具，先暂停新的 slot 迁移，核对现有任务和备份，再更新副本和主库。异步 slot 迁移尚有待确认数据时请遵循[迁移恢复约定](valkey_kibikv_server_zh.md)。

本次补丁的上游基线是 `d1a551720f5feb1a2ff5b9a7b5e22520ae77eeef`，目标是 `c949477343c6fcdd984530d905f8b73f35951da8`。本地构建后对 90 个路径的上游差异执行反向适用性检查，另行确认 Codis 定制部分未丢失。在 macOS arm64 上执行了 `make gotest`（指定本次构建的服务端）、`codis-bench` 模块测试、同步和半异步迁移及 A0–A8 全部 11 项本地集群检查，均通过。上游 Tcl 的 `unit/hotkeys`、`unit/type/string`、`unit/hashexpire`、`integration/valkey-check-rdb` 合计 712 项通过。历史 Linux 真机结果只覆盖原版本。

## 构建与部署

- 使用 `make codis-server` 或 `make build-all`。旧工作区可先运行 `make clean` 清理构建产物。服务端和 Sentinel 使用 `config/valkey.conf`、`config/sentinel.conf`。发布脚本应显式选取这两份配置，避免将旧工作区中未跟踪的配置打包。
- 可执行文件为 `bin/codis-server` 和 `bin/valkey-*`。`bin/codis-server --version` 应显示 `Valkey server v=9.2.2`。`COMMAND DOCS SLOTSRESTORE-ASYNC-AUTH2` 的 `since` 按 Valkey 分支标为 `9.2.1`，命令参数和回复保持原样。
- 同一集群只使用带 Codis 补丁的 Valkey。已有 Redis 数据请先备份，在独立集群中验证[数据迁移](data_migration_zh.md)与数据一致性。两种引擎不能混用 slot 迁移、复制和持久化文件。Dashboard 仍可离线分析 Redis RDB v13 文件。

## 验证入口

项目的集成测试、迁移测试和可选吞吐测量只启动 Valkey。外部服务端选择开关和从系统 PATH 自动查找的路径已移除。旧构建目录中的同名服务端若未通过版本检查，请在当前源码下执行 `make codis-server`。

| 用途 | 当前命令 |
| --- | --- |
| 本地半异步和同步迁移 | `python3 scripts/valkey9_local_validation.py` |
| 构建、Go 测试、产物和端到端验证 | `python3 scripts/validation/valkey/run_functional_gate.py` |
| 查看完整套件计划 | `python3 scripts/validation/suite/run_suite.py --list` |

请从调用脚本中去掉旧基线选择参数和 Tcl 步骤。独立功能验证报告改为 `valkey-gate-<run-id>.json`，套件内仍为 `gate-<suite-run-id>.json`。环境采集只报告当前 `codis-server`。详见[验证脚本索引](../scripts/validation/README.md)和 [Linux 真机验证记录](validation/README.md)。

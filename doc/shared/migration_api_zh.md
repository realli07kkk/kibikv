| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/topom/data-migration/commands/{xauth}` | 迁移内核识别的命令、分类和取键规则 |
| POST | `/api/topom/data-migration/preflight/{xauth}` | 使用创建任务的请求体进行只读预检，不创建任务 |
| PUT | `/api/topom/data-migration/check/{xauth}/{id}` | 开始或取消逐键校验 |
| GET | `/api/topom/data-migration/report/{xauth}/{id}` | 迁移进度、逐个确认分片、最终状态核对和切换清单 |
| GET | `/api/topom/data-migration/check/{xauth}/{id}` | 最近一次校验的状态和差异报告 |
| GET | `/api/topom/data-migration/jobs/{xauth}` | 任务列表（JSON 数组，按 `created_at` 新 → 旧），不含 `console_tail` |
| PUT | `/api/topom/data-migration/create/{xauth}` | 创建并立即启动任务，返回 `{"id": "<uuid-v7>"}` |
| GET | `/api/topom/data-migration/get/{xauth}/{id}` | 任务详情，额外带 `console_tail`（`console.log` 最后 4KB） |
| PUT | `/api/topom/data-migration/stop/{xauth}/{id}` | 停止任务（SIGTERM → 15s → SIGKILL），返回 `"OK"`；已结束的任务 no-op |
| PUT | `/api/topom/data-migration/remove/{xauth}/{id}` | 移除已结束的任务并尝试清理快照和任务目录，返回 `"OK"`。任务尚未结束时返回 `... is not terminal (state=running); stop it first` |
| GET | `/api/topom/data-migration/log/{xauth}/{id}?offset=&max_bytes=` | 增量读取 `shake.log`，文件不存在时回退 `console.log` |
| GET | `/api/topom/data-migration/topology/codis/{xauth}` | 当前集群 分组主库 + slot 范围预览 |

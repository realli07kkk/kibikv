---
title: RDB 大键分析与跨组对比
weight: 240
description: 从单文件找出内存大户，联合多个 Group 分析增长，区分键变大、移动与重复。
linkTitle: RDB 分析与历史对比
---

进入「RDB 数据分析」。想知道哪个前缀占用最多空间，先看单文件。想判断上周到本周为什么增长，准备两期覆盖同一批组的文件。要保存原始文件供恢复，另做[备份归档](../backup/)。

## 从单个文件开始

1. 在「单文件分析」点击「新建分析」。选择浏览器上传、Dashboard 的 `rdb_analysis_workspace` 内相对路径，或当前产品内的远程 Server。文件、报告和导出的键名按敏感数据保管。
2. 例如要拆分 `order:region:id` 的内存，将分隔符设为 `:`、深度设为 2，选取合适的 TopN。记录正则过滤和是否包含已过期键。计划做逐键对比时，两期都要在分析时开启逐键索引。
3. 等到任务成功，先核对时间、校验结果和筛选条件。检查 DB、类型、前缀、大键和最长子元素，定位内存集中的组。不同层次的前缀会包含同一键，不能把所有行相加。失败任务可能只有部分结果。
4. 文件里看到的大键不一定是流量热点。到[热点与流量](/docs/monitoring/traffic/)按同一 DB 和 slot 核对实际请求。

## 使用远程拉取

在目标 Server 上确认 `dir` 下的 `dbfilename` 已存在。设置 `codis-rdb-export-enabled yes`、专用的 `codis-rdb-export-auth`，按需通过 `codis-rdb-export-rate-limit` 控制导出速率。导出开关与密钥需重启 Server 生效。在 Dashboard 开启 `rdb_analysis_remote_fetch_enabled` 并通过受保护配置设置相同的 `rdb_analysis_remote_fetch_auth`。导出复用服务端口。启用[后端 TLS](../../security/tls/#加密后端连接)后自动使用 HTTPS，仍须配置导出密钥并隔离网络。

从控制台选择拓扑内地址，或用管理工具发起一次拉取。它读取磁盘上**已有**的 RDB，不触发 `BGSAVE`。

```sh
./bin/kibikv-admin --dashboard=127.0.0.1:18080 --rdb-analysis-remote-fetch --server=127.0.0.1:6379 --topn=20
```

拉取失败时依次检查实际主库、文件、导出认证、大小和超时。远程拉取和本地解析分别有并发限制。先确认已有任务状态，再取消或重新提交。

## 联合分析和历史对比

在「多 Group 联合分析」选择各组已成功的任务，或用「逐组拉取主库快照」。核对来源、缺组、时间差和截断提示。手工指定组号无法证明文件来自主库。即使 `all_primaries` 为真，各组仍可能在不同时间生成文件。

用「加入当前选择」按时间加入 2 至 16 期，保持组集合、过滤和统计口径相同。看每期估算内存，再比较首尾两期的新增、消失、大小变化和跨组移动。同一期重复出现的键记为 `ambiguous`。逐键索引按 DB 和键匹配，不检查值内容。需要验证迁移结果请用[一致性校验](/docs/migration/verify/)。

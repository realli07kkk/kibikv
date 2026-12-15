# Linux 真机部署契约已并入功能验证 SOP

执行和维护请直接使用 **[Linux 真机功能验证 SOP](linux_validation_sop_zh.md)**。可定位到[单机布局](linux_validation_sop_zh.md#单机验证)、[三机角色与端口](linux_validation_sop_zh.md#角色与端口)、[就绪核对](linux_validation_sop_zh.md#就绪核对)和[资源回收](linux_validation_sop_zh.md#收尾)。本页保留旧链接及当时的环境差异。

## 历史记录

| 轮次 | 实际部署 |
| --- | --- |
| ENV-01 | 双机分放 Dashboard、Proxy 与 Server，使用旧 `filesystem` coordinator。[环境记录](README.md#真机环境记录) |
| ENV-02 | 三台各跑一个 etcd 成员。host1 运行 Dashboard 并发起负载，host2/host3 各跑一个 Proxy 和一个 group 的 master。本轮验证 etcd A6。[三机 A6 记录](etcd_3_7_coordinator_a6_zh.md#2-拓扑) |
| ENV-03 | 共创建三台 ECS。全量套件使用其中一台，跑单成员 etcd、Dashboard、FE、两个 Proxy、两组主从。[Valkey 真机记录](valkey9_codis_server_zh.md#1-环境字段env-03) |
| ENV-04 | 性能专项用两台 ECS。有效 A/B 在 `ecs-a` 同机运行并划分 CPU 核，`ecs-b` 用于并行回归和微基准。[性能执行记录](performance_10x_zh.md#13-执行记录) |

单机布局沿用 ENV-03。三机布局在 ENV-02 的角色基础上增加 FE 和两组跨机副本。历史记录只能说明当轮实际执行的场景。

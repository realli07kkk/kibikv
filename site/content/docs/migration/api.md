---
title: 数据迁移 API 参考
weight: 90
description: 通过 Dashboard HTTP 接口预览拓扑、预检请求、跟踪任务和启动校验。
---

## 调用前提

仅通过受保护的管理链路调用。`{xauth}` 表示管理鉴权值，`{id}` 是任务 ID。启用控制台分权时还需满足调用身份、角色和签名要求。请在访问日志中脱敏，不要把实际鉴权值写入示例或工单。

{{< include file="shared/migration_api_zh.md" >}}

## 只读预检请求

手填端点通过 `"tls": true` 选择加密连接。提前在 Dashboard 配置[外部端点 TLS](../#外部端点-tls)。请求不接收证书路径。列表与详情的 `tls_verify=true` 表示已配置校验，连接是否成功以预检及任务状态为准。

向 `preflight` 接口发送 `POST` 请求，使用下列 JSON 请求体。将示例地址换成已授权的隔离源。在 API 中，`codis` 表示 KibiKV，`current` 指当前产品。用拓扑预览的 `groups` 填入当前端的 `expected_groups` 可在创建时复核分组。

```json
{
  "name": "orders-rehearsal",
  "mode": "sync",
  "source": {"kind": "standalone", "address": "source.example.internal:6379"},
  "target": {"kind": "codis", "codis_scope": "current"},
  "filter": {"allow_db": [0], "block_command": ["FLUSHALL", "FLUSHDB"]},
  "empty_db_before_sync": false
}
```

预检不会创建任务。向 `create` 提交同结构请求会立即启动写入，默认可覆盖同名键。收到错误时核对 HTTP 状态与 JSON 的 `Cause` 字段，避免直接重试创建。查询 `log` 时沿用上次返回的 `next_offset`，直到 `truncated` 为假。

## 发起校验

向 `check` 发送 `PUT` 请求，以下为一组示例参数。

```json
{"action":"start","keys_per_second":500,"ttl_tolerance_ms":1000}
```

用同一路径的 `GET` 查询结果。需要取消时提交 `{"action":"cancel"}`。切换前请检查[校验结论](../verify/)和完成报告。

---
title: 本地搭建第一个集群
weight: 20
description: 在一台机器上启动独立 etcd、两台 Server、Dashboard、Proxy 与控制台，并验证分片和退出流程。
---

这是一次无副本、无认证、仅监听本机的演练。请先[完成构建](/docs/deployment/)，另行准备 `etcd` 3.7.x 可执行文件。在源码根目录的**同一个 Bash 终端**按顺序执行，保留进程号供最后停止。每步检查失败都应先看日志，避免对已有实例操作。

## 1. 准备独立的 etcd

确认本机端口 `2379`、`2380`、`6379`、`6479`、`9090`、`11080`、`18080` 和 `19000` 均空闲。使用全新的临时目录和单成员 etcd，不要指向已有集群。

```bash
etcd --version
demo=$(mktemp -d)
echo "$demo"
mkdir "$demo/a" "$demo/b"
etcd --data-dir="$demo/etcd" \
  --listen-client-urls=http://127.0.0.1:2379 \
  --advertise-client-urls=http://127.0.0.1:2379 \
  --listen-peer-urls=http://127.0.0.1:2380 \
  --initial-advertise-peer-urls=http://127.0.0.1:2380 \
  --initial-cluster=default=http://127.0.0.1:2380 \
  >"$demo/etcd.log" 2>&1 &
etcd_pid=$!
```

等待选主完成，再检查产品命名空间。仅在 etcd 进程仍存活且 `namespace_keys` 为 0 时继续。

```bash
kill -0 "$etcd_pid" && ./bin/kibikv-admin --etcd=http://127.0.0.1:2379 \
  --etcd-preflight --product=kibikv-demo
```

## 2. 启动管理服务与存储

Dashboard 与 Proxy 必须使用同一个产品名。使用构建生成的 `config/valkey.conf`，其中已开启 `codis-enabled yes`。**每个 Server 单独复制一份配置**并分开保存数据。后续设置复制时可能触发 `CONFIG REWRITE`，直接共用仓库示例会把端口、目录或复制上游写回。

```bash
cat > "$demo/dashboard.toml" <<EOF
product_name = "kibikv-demo"
coordinator_name = "etcd"
coordinator_addr = "http://127.0.0.1:2379"
admin_addr = "127.0.0.1:18080"
data_migration_workspace = "$demo/migration"
rdb_analysis_workspace = "$demo/rdb"
EOF
./bin/kibikv-dashboard --config="$demo/dashboard.toml" >"$demo/dashboard.log" 2>&1 &
dashboard_pid=$!
cp config/valkey.conf "$demo/a/valkey.conf"
cp config/valkey.conf "$demo/b/valkey.conf"
./bin/kibikv-server "$demo/a/valkey.conf" --bind 127.0.0.1 --port 6379 \
  --dir "$demo/a" --pidfile "$demo/a.pid" >"$demo/a.log" 2>&1 &
a_pid=$!
./bin/kibikv-server "$demo/b/valkey.conf" --bind 127.0.0.1 --port 6479 \
  --dir "$demo/b" --pidfile "$demo/b.pid" >"$demo/b.log" 2>&1 &
b_pid=$!
```

定义本次演练的管理命令。确认两次 `PING` 都返回 `PONG`，最后一行打印 `READY`。

```bash
demo_admin() { ./bin/kibikv-admin --dashboard=127.0.0.1:18080 "$@"; }
./bin/valkey-cli -p 6379 PING
./bin/valkey-cli -p 6479 PING
demo_admin --slots-status >/dev/null && echo READY
```

## 3. 接入 Proxy 与控制台

```bash
cat > "$demo/proxy.toml" <<EOF
product_name = "kibikv-demo"
admin_addr = "127.0.0.1:11080"
proxy_addr = "127.0.0.1:19000"
EOF
./bin/kibikv-proxy --config="$demo/proxy.toml" --dashboard=127.0.0.1:18080 \
  >"$demo/proxy.log" 2>&1 &
proxy_pid=$!
./bin/kibikv-fe --listen=127.0.0.1:9090 --etcd=http://127.0.0.1:2379 \
  >"$demo/fe.log" 2>&1 &
fe_pid=$!
```

打开[本地控制台](http://127.0.0.1:9090/)，选择 `kibikv-demo`。在「Proxy 实例」确认业务地址为 `127.0.0.1:19000`，状态在线。这里没有 `mock=1`。

## 4. 创建两个组并分配 slot

```bash
demo_admin --create-group --gid=1
demo_admin --group-add --gid=1 --addr=127.0.0.1:6379
demo_admin --create-group --gid=2
demo_admin --group-add --gid=2 --addr=127.0.0.1:6479
demo_admin --rebalance
```

最后一条只预览。确认计划只涉及刚才创建的两个空组，再提交一次。

```bash
demo_admin --rebalance --confirm
```

在「slot 分片」等待两个组各有 512 个 slot，未分配和迁移中都为 0。也可用 `demo_admin --slots-status` 查看各 slot 的 `backend_addr_group_id`，应为 1 或 2，且无锁定 slot。

此时可以用 [demo 清单](/docs/deployment/plans/)核对实际入口、主库和每个 slot。单机、单入口、无副本会有风险提示。

## 5. 通过业务端口验证

```bash
./bin/valkey-cli -p 19000 SLOTSHASHKEY 'cart:{42}' 'cart:{0}'
./bin/valkey-cli -p 19000 SET 'cart:{42}' apple
./bin/valkey-cli -p 19000 SET 'cart:{0}' pear
./bin/valkey-cli -p 19000 MGET 'cart:{42}' 'cart:{0}'
```

先看到 slot ID `136` 和 `801`，接着两次 `OK`，最后依次读到 `apple` 和 `pear`。保持进程运行即可在另一终端尝试[客户端连接](/docs/development/)。如有错误，先查[常见问题](/docs/faq/)和 `"$demo"` 中的组件日志。

## 6. 结束演练

回到原终端，只停止本例成功启动并仍在运行的进程。先停业务入口，再等 Dashboard 释放产品锁。

```bash
kill "$fe_pid" "$proxy_pid"
wait "$fe_pid" "$proxy_pid"
kill "$dashboard_pid"
wait "$dashboard_pid"
./bin/kibikv-admin --etcd=http://127.0.0.1:2379 --product=kibikv-demo --show-lock
```

锁应返回 `null`。如仍有记录，先确认 Dashboard 进程状态并保留日志。最后停止存储与协调器。

```bash
kill "$a_pid" "$b_pid" "$etcd_pid"
wait "$a_pid" "$b_pid"
wait "$etcd_pid" || test "$?" -eq 143
```

如果 etcd 因收到停止信号而返回 143，最后一行会接受这个退出码。临时目录中保留本次配置、日志、etcd 元数据和业务数据。确认无需保留后可删除本次打印的目录。再次体验请从新的临时目录开始。

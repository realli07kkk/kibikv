# Codis Proxy command compatibility

## Rejected commands

Codis Proxy returns a Redis error for rejected commands. With the default
`session_break_on_failure = false`, the connection stays open. Setting it to
`true` can close the session for command-dispatch errors.

|   Command Type   |   Command Name   |
|:----------------:|:---------------- |
|   Keys           | KEYS             |
|                  | MIGRATE          |
|                  | MOVE             |
|                  | OBJECT (unless object_enabled) |
|                  | RANDOMKEY (unless global_randomkey_enabled) |
|                  | RENAME (unless same_tag_writes_enabled) |
|                  | RENAMENX (unless same_tag_writes_enabled) |
|                  | SCAN (unless global_scan_enabled) |
|                  |                  |
|   Strings        | BITOP (unless same_tag_writes_enabled) |
|                  | MSETEX (multi-key atomic write not enabled) |
|                  | MSETNX (unless same_tag_writes_enabled) |
|                  |                  |
|   Lists          | BLPOP, BRPOP, BRPOPLPUSH, BLMOVE, BLMPOP (unless blocking_commands_enabled) |
|   Sorted sets    | BZPOPMIN, BZPOPMAX, BZMPOP (unless blocking_commands_enabled) |
|                  |                  |
|   Pub/Sub        | PSUBSCRIBE       |
|                  | PUBLISH          |
|                  | PUNSUBSCRIBE     |
|                  | SUBSCRIBE        |
|                  | SSUBSCRIBE       |
|                  | SUNSUBSCRIBE     |
|                  | UNSUBSCRIBE      |
|                  |                  |
|   Transactions   | DISCARD          |
|                  | EXEC             |
|                  | EXEC IFEQ/IFNE/NX/XX (conditional EXEC) |
|                  | MULTI            |
|                  | UNWATCH          |
|                  | WATCH            |
|                  |                  |
|   Scripting      | SCRIPT (except optional LOAD and EXISTS) |
|                  |                  |
|   Server         | BGREWRITEAOF     |
|                  | BGSAVE           |
|                  | ACL (except ACL WHOAMI when Codis ACL is active) |
|                  | RESET            |
|                  | CLIENT (except LIST, INFO and opt-in extensions below) |
|                  | CLUSTER (except explicitly enabled discovery operations) |
|                  | CONFIG           |
|                  | DBSIZE (unless global_dbsize_enabled) |
|                  | DEBUG            |
|                  | FLUSHALL         |
|                  | FLUSHDB          |
|                  | HELLO (RESP2 only; rejected so SDKs fall back cleanly without switching shared backend connections to RESP3) |
|                  | LASTSAVE         |
|                  | LATENCY          |
|                  | MONITOR          |
|                  | PSYNC            |
|                  | REPLCONF         |
|                  | RESTORE (unless restore_enabled) |
|                  | SAVE             |
|                  | SHUTDOWN         |
|                  | SLAVEOF          |
|                  | SLOWLOG          |
|                  | SYNC             |
|                  | TIME (unless proxy_time_enabled) |
|                  | WAIT             |
|                  |                  |
|   Redis Cluster  | ASKING           |
|                  | READONLY (unless cluster_discovery_enabled) |
|                  | READWRITE (unless cluster_discovery_enabled) |
|                  | RESTORE-ASKING   |
|                  | CLUSTER MIGRATESLOTS |
|                  | CLUSTER GETSLOTMIGRATIONS |
|                  | CLUSTER CANCELSLOTMIGRATIONS |
|                  | CLUSTER FLUSHSLOT |
|                  | CLUSTERSCAN      |
|                  |                  |
|   Codis Slot     | SLOTSCHECK       |
|                  | SLOTSDEL         |
|                  | SLOTSMGRTONE     |
|                  | SLOTSMGRTSLOT    |
|                  | SLOTSMGRTTAGONE  |
|                  | SLOTSMGRTTAGSLOT |
|                  | SLOTSMGRTONE-ASYNC |
|                  | SLOTSMGRTSLOT-ASYNC |
|                  | SLOTSMGRTTAGONE-ASYNC |
|                  | SLOTSMGRTTAGSLOT-ASYNC |
|                  | SLOTSMGRT-ASYNC-FENCE |
|                  | SLOTSMGRT-ASYNC-CANCEL |
|                  | SLOTSMGRT-ASYNC-STATUS |
|                  | SLOTSMGRT-EXEC-WRAPPER |
|                  | SLOTSRESTORE-ASYNC |
|                  | SLOTSRESTORE-ASYNC-AUTH |
|                  | SLOTSRESTORE-ASYNC-ACK |

## Supported extensions

`script_exists_enabled` queries up to 256 digests with SCRIPT EXISTS. Each
result is 1 only when all slot-owning primaries have the script.
`script_load_enabled` adds SCRIPT LOAD and also allows EXISTS. LOAD validates
the SHA1 from every primary. Partial loads are possible on failure. Check
coverage again after a restart or failover. Neither replicas nor mirrors are
preloaded. Other SCRIPT subcommands remain blocked.

`object_enabled` permits OBJECT ENCODING, FREQ, IDLETIME, REFCOUNT and HELP. `proxy_time_enabled` reports the local proxy clock via TIME. `global_randomkey_enabled` samples a primary weighted by the current DB's owned keys, then checks the returned key's ownership and ACL. All three options default to false.

`memory_extensions_enabled` adds MEMORY HELP, STATS and DOCTOR. Pass a known primary address to DOCTOR or to query a single node's STATS. Without an address STATS sums selected counters across primaries for all DBs. PURGE and MALLOC-STATS are unavailable.

`global_info_enabled` adds `INFO AGGREGATE [ALL | CLIENTS MEMORY STATS KEYSPACE]` for selected primary counters. The keyspace section covers physical keys in the current DB. Plain `INFO` and `INFO <backend-addr> [section ...]` retain their existing behavior.

`global_dbsize_enabled` enables `DBSIZE` for the current logical DB. Counts come from the owning primaries' `SLOTSINFO` replies, excluding replicas and keys in the wrong shard. All primaries must answer successfully.

`global_scan_enabled` opts into `SCAN cursor [MATCH pattern] [COUNT n] [TYPE type]` across stable primary slots. Keep the same proxy process, account, DB and filters. Continue through empty pages until the cursor returns to 0. Reconnects to that process can reuse an unexpired cursor. Restart from 0 after topology changes or cursor expiry and tolerate duplicates.

`SLOTSINFO <backend-addr>` queries slot key counts on the specified backend.
`SLOTSMAPPING` reports the proxy's current slot routing table.
`SLOTSSCAN <slot> <cursor> [COUNT n]` iterates the keys of one slot and returns
the next cursor plus a key batch. `SLOTSHASHKEY key [key ...]` returns the
Codis slot id of each key. Both are Codis Server commands that the proxy
routes: `SLOTSSCAN` by its slot argument, `SLOTSHASHKEY` by its first key.

`SLOTSRESTORE key ttlms payload [key ttlms payload ...]` writes RDB fragments
straight into the slots of the given keys and is the write path used by
migration tooling. The proxy routes the request by its first key, so every key
in one `SLOTSRESTORE` request must belong to the same slot. The separate `restore_enabled` switch allows a single-key RESTORE to a stable primary.
REPLACE requires `restore_replace_enabled` as well. Only restore trusted DUMP
payloads up to 16 MiB. RESTORE-ASKING remains disabled.

`CLIENT INFO` returns the current session and its effective database.

`CLIENT LIST` is supported by codis proxy and returns the client connections
attached to the current proxy instance. `client_extensions_enabled` adds ID,
SETNAME, GETNAME and SETINFO. KILL requires both this and `client_kill_enabled`
and only accepts an exact ID or address. Other subcommands remain disallowed.

`CLUSTER NODES` is supported only when `cluster_nodes_compat` is set to `self`
or `all` in codis proxy config. It returns a limited fake Redis Cluster node
list for cluster-mode client bootstrap. With `cluster_discovery_enabled`,
SLOTS, SHARDS, INFO and KEYSLOT are available. READONLY and READWRITE handshakes
leave proxy read routing unchanged. The logical discovery view uses 16384 slots.
The physical router keeps its 1024 slots. There is no Redis Cluster routing, MOVED/ASK,
cluster bus, or failover semantics. Old configs keep the default `disabled`
behavior; `all` mode requires `etcd_register_online = true` and reads the etcd
online records (`/codis3/{product}/online-proxies`), filtering duplicate or
invalid records before building the logical node list.

`sentinel_discovery_enabled` enables only `SENTINEL get-master-addr-by-name <product_name>`.
It returns this proxy's client endpoint. No election or Sentinel event stream is provided.

Redis Stream commands are supported as a constrained proxy-routing
subset. Single-key commands such as `XADD`, `XDEL`, `XTRIM`, `XACK`, `XLEN`,
`XPENDING`, `XRANGE`, and `XREVRANGE` are routed by their stream key. `XGROUP`
supports `CREATE`, `SETID`, `DESTROY`, `CREATECONSUMER`, and `DELCONSUMER`,
and `XINFO` supports `STREAM`, `GROUPS`, and `CONSUMERS`; both route by the
stream key argument after the subcommand. Non-blocking `XREAD` and `XREADGROUP`
are supported when all stream keys in one request share the same hash tag/key.
With `blocking_commands_enabled`, [dedicated connections](proxy_stateful_zh.md#阻塞命令) also support `BLOCK` under the same key restriction. Cross-hash-tag multi-stream requests,
`XGROUP HELP`, `XINFO HELP`, and unknown Stream subcommands are rejected by
proxy instead of being forwarded to an arbitrary backend slot.

Valkey 9.2 commands are supported as a constrained proxy-routing subset. Every
command below takes its single key as `argv[1]`, so the proxy routes it with the
default hash-key index to the shard that owns the key: `INCREX` and `DELIFEQ`
(strings), the Path Hash write commands `PHSET`, `PHMSET`, `PHDEL`, `PHPATHDEL`,
and the Path Hash read commands `PHGET`, `PHMGET`, `PHGETALL`, `PHPATHCOUNT`,
`PHPATHEXISTS`, `PHPREFIXES`, `PHSCAN`, `PHPATHSCAN`. The cursor-based `PHSCAN`
and `PHPATHSCAN` stay on the primary like `HSCAN` / `SSCAN` / `ZSCAN`; the other
read commands may go to a replica. Path Hash payloads use the Valkey syntax
`PHSET key path FIELDS n field value ...`.

Proxy also rejects `WAITAOF`, `FCALL`, `FCALL_RO`, `SPUBLISH`, `REPLICAOF`, `FAILOVER`, `SWAPDB`,
`FUNCTION`, `MODULE`, other `SENTINEL` operations, `COMMANDLOG`, `HOTKEYS` and internal async
migration DUMP, AUTH2 and SELECT operations. Shared backend connections cannot
safely block or carry per-client replication barriers. `MSETEX` stays disabled.

Hash field TTL commands, `HGETEX`, `HSETEX`, `HGETDEL`, `GETEX`, `GETDEL` and
`DELEX` are explicitly routed. `MEMORY USAGE` is available with default settings.
`UNLINK` is split like DEL. Use the [offline compatibility check](proxy_protocol_extensions_zh.md#命令预检与键定位)
to review command names and restrictions before switching clients.

## Commands that require colocated keys

Opt-in exceptions are available for distinct tags. Set `cross_slot_touch_enabled`
to sum TOUCH counts across primaries, or `cross_slot_sets_enabled` to enable
SUNION, SINTER, SDIFF and SINTERCARD using bounded SSCAN reads.
`cross_slot_zsets_enabled` allows ZUNION, ZINTER, ZDIFF and ZINTERCARD, including
mixed set and sorted-set inputs. `cross_slot_lcs_enabled` permits LCS for strings
up to 64 KiB each with a limit of 2,097,152 matrix cells. These operations
have no snapshot isolation. Cross-slot STORE and SMOVE remain blocked. See the
[resource limits](proxy_protocol_extensions_zh.md#跨槽只读运算与-touch).

By default the proxy checks all declared keys, including destinations. Distinct keys
must have the same hash tag. Requests with mismatched tags return CROSSSLOT
before dispatch, even when both tags happen to hash to the same slot.
Use the same key for untagged inputs or migrate related keys to a shared tag.

- With `same_tag_writes_enabled`, RENAME, RENAMENX, MSETNX and BITOP are
  forwarded intact to one stable primary. Locked or migrating slots are rejected.
- Lists include RPOPLPUSH, LMOVE and LMPOP.
- Sets include SDIFF, SINTER, SUNION, their STORE forms, SINTERCARD and SMOVE.
- Sorted sets include ZINTER, ZDIFF, ZUNION, their STORE forms, ZINTERCARD,
  ZRANGESTORE and ZMPOP.
- Other commands include GEOSEARCHSTORE, PFMERGE, PFCOUNT, TOUCH, COPY
  (current DB only), LCS, EVAL, EVALSHA, EVAL_RO and EVALSHA_RO.
- Scripts remain responsible for declaring the keys they access.

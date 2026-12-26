'use strict';

consoleApp.service('MockApi', ['$q', '$timeout', '$window', function ($q, $timeout, $window) {
    var products = ['kibikv-demo', 'kibikv-order', 'kibikv-cache'];
    var params = new URLSearchParams($window.location.search || '');
    var scenario = params.get('scenario') || 'normal';
    const walkthrough=['healthy','lag','hotspot','proxy-down','failover','rebalance','backup-stale','migration-diff'].includes(scenario);
    var clusters = {};
    var pitrStates = [
        'pending', 'validating', 'checking_prereq', 'checking_feasibility',
        'shutting_down', 'snapshotting', 'truncating', 'restarting',
        'waiting_load', 'resyncing_replicas', 'succeeded'
    ];
    var pitrStepNames = [
        'validate', 'prereq', 'feasibility', 'shutdown', 'snapshot',
        'truncate', 'restart', 'wait-load', 'resync'
    ];

    function timestamp() {
        return new Date().toISOString();
    }

    function readable(size) {
        var value = Number(size) || 0;
        var units = ['B', 'KB', 'MB', 'GB', 'TB'];
        var index = 0;
        while (value >= 1024 && index < units.length - 1) {
            value /= 1024;
            index++;
        }
        return value.toFixed(index === 0 ? 0 : 2) + ' ' + units[index];
    }

    function failure(status, cause) {
        return {status: status, data: {Cause: cause}};
    }

    function fail(status, cause) {
        throw failure(status, cause);
    }

    function delayed(handler, delay) {
        var deferred = $q.defer();
        $timeout(function () {
            try {
                deferred.resolve(angular.copy(handler()));
            } catch (error) {
                deferred.reject(error && error.data ? error : failure(500, String(error)));
            }
        }, delay);
        return deferred.promise;
    }

    function integer(value, label, minimum, maximum) {
        var text = String(value === undefined || value === null ? '' : value);
        if (!/^-?\d+$/.test(text)) {
            fail(800, 'invalid ' + label);
        }
        var parsed = Number(text);
        if ((minimum !== undefined && parsed < minimum) || (maximum !== undefined && parsed > maximum)) {
            fail(800, 'invalid ' + label);
        }
        return parsed;
    }

    function flag(value) {
        if (value === true || value === false) {
            return value;
        }
        if (String(value) !== '0' && String(value) !== '1') {
            fail(800, 'expected flag value 0 or 1');
        }
        return String(value) === '1';
    }

    function queryInt(query, name, fallback) {
        var raw = query ? query.get(name) : null;
        if (raw === null || raw === undefined || raw === '') {
            return fallback;
        }
        return integer(raw, name);
    }

    function decode(value) {
        try {
            return decodeURIComponent(value || '');
        } catch (ignore) {
            return value || '';
        }
    }

    function canonicalPath(path) {
        var value = String(path || '/').split('?')[0].split('#')[0] || '/';
        value = value.replace(/\/(?:\{xauth\}|[0-9a-f]{32})(?=\/|$)/i, '/{xauth}');
        if (value.length > 1) {
            value = value.replace(/\/+$/, '');
        }
        return value.charAt(0) === '/' ? value : '/' + value;
    }

    function match(path, pattern) {
        var actual = path.split('/');
        var expected = pattern.split('/');
        if (actual.length !== expected.length) {
            return null;
        }
        var values = {};
        for (var i = 0; i < expected.length; i++) {
            if (expected[i].charAt(0) === ':') {
                values[expected[i].slice(1)] = decode(actual[i]);
            } else if (actual[i] !== expected[i]) {
                return null;
            }
        }
        return values;
    }

    function makeGroup(state, id) {
        return {id: id, servers: [], promoting: {}, out_of_sync: false};
    }

    function makeServer(address, datacenter) {
        return {
            server: address,
            datacenter: datacenter || '',
            action: {},
            replica_group: false
        };
    }

    function seedPitrJob(state, id, group, failed) {
        var created = new Date(Date.now() - 3600000).toISOString();
        var names = failed ? ['validate', 'prereq'] : pitrStepNames;
        var steps = names.map(function (name, index) {
            return {
                name: name,
                status: failed && index === names.length - 1 ? 'failed' : 'done',
                started_at: created,
                finished_at: created,
                error: failed && index === names.length - 1 ? 'appendonly or aof-timestamp-enabled is disabled' : ''
            };
        });
        return {
            id: id,
            product_name: state.product,
            group_id: group.id,
            server_addr: group.servers[0].server,
            truncate_ts: Math.floor(Date.now() / 1000) - 3600,
            aof_dir: '/var/lib/kibikv/' + state.product + '/appendonlydir',
            aof_manifest: '/var/lib/kibikv/' + state.product + '/appendonlydir/appendonly.aof.manifest',
            last_segment_file: 'appendonly.aof.2.incr.aof',
            state: failed ? 'failed' : 'succeeded',
            steps: steps,
            created_at: created,
            updated_at: created,
            error: failed ? 'PITR prerequisite check failed' : '',
            _progress: failed ? 2 : pitrStates.length - 1
        };
    }

    function createCluster(product, productIndex) {
        var state = {
            product: product,
            productIndex: productIndex,
            tick: 0,
            proxySequence: 0,
            groupSequence: 0,
            pitrSequence: 0,
            rdbSequence: 0,
            proxies: [],
            groups: [],
            sentinels: [],
            slots: [],
            proxyIssues: {},
            serverIssues: {},
            proxyMetrics: {},
            groupMetrics: {},
            slotAction: {disabled: false, interval: 1000},
            acl: {revision: 0, enabled: false, sync_status: 'not_configured', users: []},
            qps: {revision: 0, limit: 0, enabled: false, sync_status: 'not_configured'},
            pitrJobs: [],
            migrationJobs: [],
            migrationSequence: 0,
            rdbJobs: {}
        };
        if (scenario === 'empty') {
            return state;
        }

        for (var i = 0; i < 4; i++) {
            var token = 'proxy-' + (productIndex + 1) + '-00' + (i + 1);
            var host = '10.' + (20 + productIndex) + '.0.' + (10 + i);
            state.proxies.push({
                id: i + 1,
                token: token,
                start_time: timestamp(),
                admin_addr: host + ':' + (11080 + i),
                proto_type: 'tcp4',
                proxy_addr: host + ':' + (11000 + i),
                product_name: product,
                pid: 4200 + i,
                hostname: 'kibikv-proxy-' + (i + 1),
                datacenter: i % 2 ? 'az-b' : 'az-a'
            });
            state.proxyMetrics[token] = {
                commands: 1800000 + i * 173000,
                fails: 12 + i * 3,
                redisErrors: 2 + i
            };
            if (i === 2) {
                state.proxyIssues[token] = 'error';
            } else if (i === 3) {
                state.proxyIssues[token] = 'pending';
            }
        }
        state.proxySequence = 4;

        for (var gid = 1; gid <= 3; gid++) {
            var group = makeGroup(state, gid);
            for (var serverIndex = 0; serverIndex < 2; serverIndex++) {
                var address = '10.' + (20 + productIndex) + '.' + gid + '.' + (20 + serverIndex) + ':6379';
                group.servers.push(makeServer(address, serverIndex ? 'az-b' : 'az-a'));
                if (gid === 2 && serverIndex === 1) {
                    state.serverIssues[address] = 'replica-down';
                }
                if (gid === 3 && serverIndex === 0) {
                    state.serverIssues[address] = 'collection';
                }
            }
            state.groups.push(group);
            state.groupMetrics[gid] = {
                memory: (512 + gid * 192 + productIndex * 64) * 1024 * 1024,
                keys: 86000 + gid * 37000 + productIndex * 9000
            };
        }
        state.groupSequence = 3;

        state.sentinels = [
            '10.' + (20 + productIndex) + '.0.30:26379',
            '10.' + (20 + productIndex) + '.0.31:26379'
        ];
        state.sentinelOutOfSync = false;

        for (var sid = 0; sid < 1024; sid++) {
            state.slots.push({id: sid, group_id: Math.floor(sid * 3 / 1024) + 1, action: {}});
        }
        for (var migrating = 120; migrating < 128; migrating++) {
            state.slots[migrating].action = {index: 0, state: 'migrating', target_id: 2};
        }
        for (var pending = 700; pending < 712; pending++) {
            state.slots[pending].action = {index: 0, state: 'pending', target_id: 1};
        }

        state.acl = {
            revision: 3,
            enabled: true,
            sync_status: 'ready',
            updated_at: new Date(Date.now() - 300000).toISOString(),
            users: [
                {name: 'default', enabled: true, password_count: 1, rules: ['~*', '+@all']},
                {name: 'app', enabled: true, db: 0, password_count: 1, rules: ['~app:*', '+get', '+set', '+del', '+expire']},
                {name: 'readonly', enabled: true, password_count: 1, rules: ['~*', '+get', '+mget', '+exists', '+ttl']}
            ]
        };
        state.qps = {revision: 2, limit: 24000 + productIndex * 4000, enabled: true, sync_status: 'ready'};
        state.pitrJobs = [
            seedPitrJob(state, 'pitr-' + (productIndex + 1) + '-001', state.groups[0], false),
            seedPitrJob(state, 'pitr-' + (productIndex + 1) + '-002', state.groups[1], true)
        ];
        state.pitrSequence = 2;
        state.migrationJobs = seedMigrationJobs(state);
        state.migrationSequence = state.migrationJobs.length;
        if (walkthrough) {
            state.proxyIssues={};
            state.serverIssues={};
            if (scenario==='proxy-down') state.proxyIssues[state.proxies[0].token]='error';
            if (scenario==='failover') state.sentinelOutOfSync=true;
            if (scenario!=='rebalance') state.slots.forEach(s=>s.action={});
            state.pitrJobs=[];
            if (scenario==='migration-diff') {
                const job=state.migrationJobs.find(j=>j.state==='succeeded');
                job._check=mockDifference(500,2000);
                state.migrationJobs=[job];
            } else state.migrationJobs=[];
        }
        return state;
    }

    products.forEach(function (product, index) {
        clusters[product] = createCluster(product, index);
    });

    function cluster(product) {
        if (!clusters[product]) {
            fail(404, 'unknown product ' + product);
        }
        return clusters[product];
    }

    function requireGroup(state, id) {
        var wanted = integer(id, 'group id', 1, 9999);
        for (var i = 0; i < state.groups.length; i++) {
            if (state.groups[i].id === wanted) {
                return state.groups[i];
            }
        }
        fail(800, 'group ' + wanted + ' not found');
    }

    function requireProxy(state, token) {
        for (var i = 0; i < state.proxies.length; i++) {
            if (state.proxies[i].token === token) {
                return state.proxies[i];
            }
        }
        fail(800, 'proxy ' + token + ' not found');
    }

    function findServer(state, address) {
        for (var i = 0; i < state.groups.length; i++) {
            var servers = state.groups[i].servers;
            for (var j = 0; j < servers.length; j++) {
                if (servers[j].server === address) {
                    return {group: state.groups[i], server: servers[j], index: j};
                }
            }
        }
        return null;
    }

    function ensureSlots(state) {
        if (state.slots.length === 1024) {
            return;
        }
        var existing = {};
        state.slots.forEach(function (slot) {
            existing[slot.id] = slot;
        });
        state.slots = [];
        for (var i = 0; i < 1024; i++) {
            state.slots.push(existing[i] || {id: i, group_id: 0, action: {}});
        }
    }

    function requireSlot(state, id) {
        ensureSlots(state);
        var sid = integer(id, 'slot id', 0, 1023);
        return state.slots[sid];
    }

    function overview(state) {
        return {
            version: 'Mock · 演示数据',
            model: {
                product_name: state.product,
                admin_addr: '10.' + (20 + state.productIndex) + '.0.2:18080',
                tls: {mutual:true,expires_at_ms:Date.now()+17*86400000,sha256:'5eca'.repeat(16)},
                start_time: new Date(Date.now() - 86400000).toISOString()
            },
            config: {
                product_name: state.product,
                coordinator_name: 'etcd',
                coordinator_addr: 'http://127.0.0.1:2379',
                migration_method: 'semi-async',
                migration_parallel_slots: 4,
                pitr_enabled: true,
                rdb_analysis_workspace: '/tmp/kibikv-rdb-analysis'
            },
            stats: buildStats(state)
        };
    }

    function buildStats(state) {
        state.tick++;
        var raw = {
            proxy: {models: state.proxies, stats: {}},
            group: {models: state.groups, stats: {}},
            sentinels: {
                model: {servers: state.sentinels, out_of_sync: !!state.sentinelOutOfSync},
                stats: {},
                masters: {}
            },
            slots: state.slots,
            slot_action: {
                disabled: state.slotAction.disabled,
                interval: state.slotAction.interval,
                failed: false,
                remain: 0,
                progress: {status: 'idle', remain: 0}
            }
        };

        state.proxies.forEach(function (proxy, index) {
            var issue = state.proxyIssues[proxy.token];
            if (issue === 'error') {
                raw.proxy.stats[proxy.token] = {error: 'mock proxy admin connection refused'};
                return;
            }
            var pending = issue === 'pending';
            var wave = Math.sin((state.tick + index * 2) / 3) * 850 + Math.cos((state.tick + index) / 5) * 320;
            var qps = pending ? 0 : Math.max(100, Math.round(5200 + index * 1150 + state.productIndex * 400 + wave));
            var alive = pending ? 0 : Math.max(1, Math.round(180 + index * 45 + Math.sin((state.tick + index) / 4) * 24));
            var metrics = state.proxyMetrics[proxy.token];
            metrics.commands += qps * 3;
            if (!pending && (state.tick + index) % 7 === 0) {
                metrics.fails += 1 + index;
                metrics.redisErrors += index % 2;
            }
            var stats = {
                online: !pending,
                ops: {qps: qps, total: metrics.commands, fails: metrics.fails, redis: {errors: metrics.redisErrors}},
                sessions: {alive: alive, total: alive + (pending ? 0 : 24 + index * 3)},
                sentinels: {switched: !walkthrough && index === 1 && state.tick % 11 === 0},
                backend: {primary_only: false},
                qps_limit: {
                    revision: state.qps.revision,
                    limit: state.qps.limit,
                    enabled: state.qps.enabled,
                    accepted: qps * 3,
                    rejected: state.qps.enabled && qps > state.qps.limit ? qps - state.qps.limit : 0
                }
            };
            if (scenario === 'partial') {
                if (index === 0) {
                    delete stats.ops.qps;
                }
                if (index === 1) {
                    delete stats.sessions.alive;
                }
                if (index === 2) {
                    stats.ops.redis = null;
                }
            }
            raw.proxy.stats[proxy.token] = {timeout: false, error: '', stats: stats};
        });

        state.groups.forEach(function (group) {
            var metrics = state.groupMetrics[group.id];
            if (!metrics) {
                metrics = state.groupMetrics[group.id] = {memory: 536870912, keys: 1000};
            }
            var memory = Math.max(0, Math.round(metrics.memory * (1 + Math.sin((state.tick + group.id) / 6) * 0.018)));
            var keys = Math.max(0, Math.round(metrics.keys + state.tick * (group.id + 1) + Math.sin(state.tick / 4) * 18));
            group.servers.forEach(function (server, serverIndex) {
                var issue = state.serverIssues[server.server];
                if (issue === 'collection') {
                    raw.group.stats[server.server] = {error: 'mock Redis stats collection failed'};
                    return;
                }
                var stats = {
                    server_name: 'valkey',
                    valkey_version: '9.2.2',
                    redis_version: '7.2.4',
                    used_memory: memory + serverIndex * 3145728,
                    maxmemory: 8589934592,
                    run_id: 'run-' + state.productIndex + '-' + group.id + '-' + serverIndex + '-' + server.server.replace(/\D/g, ''),
                    db0: 'keys=' + keys + ',expires=' + Math.floor(keys * 0.18) + ',avg_ttl=3600000',
                    db1: 'keys=' + Math.floor(keys * 0.04) + ',expires=0,avg_ttl=0'
                };
                if (scenario==='lag' && group.id===2) {
                    stats.master_repl_offset=134217728;
                    if (serverIndex>0) stats.slave_repl_offset=67108864;
                }
                if (serverIndex > 0) {
                    stats.master_addr = group.servers[0].server;
                    stats.master_link_status = issue === 'replica-down' ? 'down' : 'up';
                }
                if (scenario === 'partial') {
                    if (group.id === 1 && serverIndex === 0) {
                        delete stats.used_memory;
                    }
                    if (group.id === 2 && serverIndex === 0) {
                        delete stats.db0;
                    }
                    if (serverIndex === 1) {
                        delete stats.maxmemory;
                    }
                }
                raw.group.stats[server.server] = {timeout: false, error: '', stats: stats};
            });
        });

        state.sentinels.forEach(function (address, sentinelIndex) {
            var stats = {sentinel_masters: state.groups.length};
            state.groups.forEach(function (group, groupIndex) {
                var down = !walkthrough && sentinelIndex === 1 && groupIndex === 1;
                stats['master' + groupIndex] = 'name=' + state.product + '-' + group.id +
                    ',status=' + (down ? 's_down' : 'ok') + ',slaves=' + Math.max(0, group.servers.length - 1) +
                    ',sentinels=' + state.sentinels.length;
                if (group.servers.length) {
                    const promoted=scenario==='failover' && group.id===1 && group.servers.length>1;
                    raw.sentinels.masters[group.id] = group.servers[promoted?1:0].server;
                }
            });
            raw.sentinels.stats[address] = {timeout: false, error: '', stats: stats};
        });

        var actions = state.slots.filter(function (slot) {
            return slot.action && slot.action.state;
        });
        raw.slot_action.remain = actions.length;
        raw.slot_action.progress = {
            status: state.slotAction.disabled ? 'disabled' : (actions.length ? 'migrating' : 'idle'),
            remain: actions.length
        };
        [raw.proxy, raw.group, raw.sentinels].forEach(function (collection) {
            angular.forEach(collection.stats, function (wrapper) {
                wrapper.unixtime = Math.floor(Date.now() / 1000);
            });
        });
        return raw;
    }

    function createProxy(state, address) {
        if (!address) {
            fail(800, 'missing proxy address');
        }
        for (var i = 0; i < state.proxies.length; i++) {
            if (state.proxies[i].proxy_addr === address) {
                fail(800, 'proxy ' + address + ' already exists');
            }
        }
        var sequence = ++state.proxySequence;
        var token = 'proxy-' + (state.productIndex + 1) + '-' + String(sequence).padStart(4, '0');
        var parts = address.split(':');
        var port = parts.length > 1 ? integer(parts.pop(), 'proxy port', 1, 65535) : 11000;
        var admin = parts.join(':') + ':' + (port + 1000 > 65535 ? port - 1000 : port + 1000);
        state.proxies.push({
            id: sequence,
            token: token,
            start_time: timestamp(),
            admin_addr: admin,
            proto_type: 'tcp4',
            proxy_addr: address,
            product_name: state.product,
            pid: 5000 + sequence,
            hostname: 'kibikv-proxy-' + sequence,
            datacenter: 'az-a'
        });
        state.proxyIssues[token] = 'pending';
        state.proxyMetrics[token] = {commands: 0, fails: 0, redisErrors: 0};
        return {token: token};
    }

    function removeProxy(state, token) {
        requireProxy(state, token);
        state.proxies = state.proxies.filter(function (proxy) {
            return proxy.token !== token;
        });
        delete state.proxyIssues[token];
        delete state.proxyMetrics[token];
        return {};
    }

    function createGroup(state, id) {
        var gid = integer(id, 'group id', 1, 9999);
        for (var i = 0; i < state.groups.length; i++) {
            if (state.groups[i].id === gid) {
                fail(800, 'group ' + gid + ' already exists');
            }
        }
        var group = makeGroup(state, gid);
        state.groups.push(group);
        state.groups.sort(function (a, b) { return a.id - b.id; });
        state.groupMetrics[gid] = {memory: 536870912, keys: 0};
        state.groupSequence = Math.max(state.groupSequence, gid);
        return {id: gid};
    }

    function removeGroup(state, id) {
        var group = requireGroup(state, id);
        if (group.servers.length) {
            fail(800, 'group ' + group.id + ' is not empty');
        }
        state.groups = state.groups.filter(function (item) { return item.id !== group.id; });
        delete state.groupMetrics[group.id];
        state.slots.forEach(function (slot) {
            if (slot.group_id === group.id) {
                slot.group_id = 0;
            }
            if (slot.action && slot.action.target_id === group.id) {
                slot.action = {};
            }
        });
        return {};
    }

    function resyncGroup(state, group) {
        group.out_of_sync = false;
        group.promoting = {};
        group.servers.forEach(function (server) {
            server.action = {};
            delete state.serverIssues[server.server];
        });
        return {};
    }

    function addGroupServer(state, gid, address, datacenter) {
        var group = requireGroup(state, gid);
        if (!address) {
            fail(800, 'missing server address');
        }
        if (findServer(state, address)) {
            fail(800, 'server ' + address + ' already exists');
        }
        group.servers.push(makeServer(address, datacenter));
        group.out_of_sync = false;
        return {};
    }

    function deleteGroupServer(state, gid, address) {
        var group = requireGroup(state, gid);
        var index = -1;
        group.servers.forEach(function (server, serverIndex) {
            if (server.server === address) {
                index = serverIndex;
            }
        });
        if (index < 0) {
            fail(800, 'server ' + address + ' not found in group ' + group.id);
        }
        if (index === 0 && group.servers.length > 1) {
            fail(800, 'cannot remove master while replicas remain');
        }
        group.servers.splice(index, 1);
        delete state.serverIssues[address];
        return {};
    }

    function promoteGroupServer(state, gid, address) {
        var group = requireGroup(state, gid);
        var index = -1;
        group.servers.forEach(function (server, serverIndex) {
            if (server.server === address) {
                index = serverIndex;
            }
        });
        if (index < 0) {
            fail(800, 'server ' + address + ' not found in group ' + group.id);
        }
        if (index > 0) {
            group.servers.unshift(group.servers.splice(index, 1)[0]);
        }
        group.promoting = {};
        group.out_of_sync = false;
        return {};
    }

    function setReplicaGroup(state, gid, address, value) {
        var group = requireGroup(state, gid);
        var found = findServer(state, address);
        if (!found || found.group.id !== group.id) {
            fail(800, 'server ' + address + ' not found in group ' + group.id);
        }
        found.server.replica_group = flag(value);
        return {};
    }

    function setSyncAction(state, address, active) {
        var found = findServer(state, address);
        if (!found) {
            fail(800, 'server ' + address + ' not found');
        }
        found.server.action = active ? {index: 0, state: 'pending'} : {};
        return {};
    }

    function createSlotsSome(state, from, to, count) {
        var source = requireGroup(state, from).id;
        var target = requireGroup(state, to).id;
        var wanted = integer(count, 'slots number', 1, 1024);
        if (source === target) {
            fail(800, 'source and target groups must differ');
        }
        ensureSlots(state);
        var candidates = state.slots.filter(function (slot) {
            return slot.group_id === source && (!slot.action || !slot.action.state);
        });
        if (candidates.length < wanted) {
            fail(800, 'only ' + candidates.length + ' slots are available for migration');
        }
        candidates.slice(0, wanted).forEach(function (slot) {
            slot.action = {index: 0, state: 'pending', target_id: target};
        });
        return {count: wanted};
    }

    function createSlotsRange(state, beg, end, gid) {
        var first = integer(beg, 'slot begin', 0, 1023);
        var last = integer(end, 'slot end', 0, 1023);
        var target = requireGroup(state, gid).id;
        if (first > last) {
            fail(800, 'slot begin must not exceed slot end');
        }
        ensureSlots(state);
        for (var i = first; i <= last; i++) {
            state.slots[i].action = {index: 0, state: 'pending', target_id: target};
        }
        return {count: last - first + 1};
    }

    function rebalancePlan(state) {
        ensureSlots(state);
        var groups = state.groups.filter(function (g) { return g.servers.length; })
            .map(function (g) { return g.id; }).sort(function (a, b) { return a - b; });
        var plan = {};
        if (!groups.length) { return plan; }
        var counts = {};
        var targets = {};
        groups.forEach(function (id, index) {
            counts[id] = 0;
            targets[id] = Math.floor(state.slots.length / groups.length) + (index < state.slots.length % groups.length ? 1 : 0);
        });
        state.slots.forEach(function (slot) {
            var id = slot.action && slot.action.state ? slot.action.target_id : slot.group_id;
            counts[id] = (counts[id] || 0) + 1;
        });
        state.slots.forEach(function (slot) {
            if (slot.action && slot.action.state || counts[slot.group_id] <= (targets[slot.group_id] || 0)) { return; }
            var target = groups.find(function (id) { return counts[id] < targets[id]; });
            if (target) {
                counts[slot.group_id]--;
                counts[target]++;
                plan[slot.id] = target;
            }
        });
        return plan;
    }

    function applyRebalance(state, plan) {
        Object.keys(plan).forEach(function (id) {
            state.slots[id].action = {index: 0, state: 'pending', target_id: plan[id]};
        });
        return plan;
    }

    function aclView(state) {
        return {
            revision: state.acl.revision,
            enabled: state.acl.enabled,
            sync_status: state.acl.sync_status,
            users: state.acl.users,
            roles: state.acl.roles||[],
            updated_at: state.acl.updated_at || ''
        };
    }

    function replaceACL(state, data) {
        if (!data || !Array.isArray(data.users)) {
            fail(800, 'ACL update requires a users array');
        }
        if (data.expected_revision != null && data.expected_revision !== state.acl.revision) {
            fail(800, 'acl revision conflict');
        }
        var previous = {};
        state.acl.users.forEach(function (user) { previous[user.name] = user; });
        var names = {};
        var users = data.users.map(function (input) {
            var name = String(input.name || '').trim();
            if (!name || names[name] || !Array.isArray(input.rules)) {
                fail(800, 'invalid or duplicate ACL user ' + name);
            }
            names[name] = true;
            var old = previous[name] || {};
            var user = {
                name: name,
                enabled: !!input.enabled,
                password_count: (old.password_count || 0) + (input.new_password ? 1 : 0),
                rules: input.rules.slice()
            };
            if (!input.new_password && !old.password_count && !input.password_hashes) {
                user.password_count = 0;
            } else if (!input.new_password) {
                user.password_count = old.password_count || (input.password_hashes ? input.password_hashes.length : 1);
            }
            if (input.db !== undefined && input.db !== null && input.db !== '') {
                user.db = integer(input.db, 'ACL user db', 0);
            }
            return user;
        });
        state.acl = {
            revision: state.acl.revision + 1,
            roles: data.roles || state.acl.roles || [],
            enabled: !!data.enabled,
            sync_status: 'ready',
            users: users,
            updated_at: timestamp()
        };
        return aclView(state);
    }

    function mockAuthGuard(state, query, body) {
        const ip='192.0.2.23';
        if (body) {
            if (body.ip!==ip || body.token!=='p1' || body.boot!=='b1' || body.lock_id!=='2' || !body.confirm || state.unlocked) fail(409,'stale lock');
            state.unlocked=true;
            return 'unlocked';
        }
        const rows=state.unlocked || query.get('ip') && query.get('ip')!==ip ? [] :
            [{ip,lock_id:'2',failures:5,until_ms:Date.now()+45000}];
        return [{token:'p1',boot:'b1',address:'10.0.0.1:19000',status:'ready',enabled:true,managed:true,max_failures:5,duration_ms:60000,
            tracked_ips:state.unlocked?0:1,locked_ips:state.unlocked?0:1,failures:11,locks:2,unlocks:1,manual_unlocks:state.unlocked?1:0,matched:rows.length,rows},
            {token:'p2',boot:'b2',address:'10.0.0.2:19000',status:'summary',enabled:true,max_failures:5,duration_ms:60000,tracked_ips:2,locked_ips:1,failures:7,locks:1,unlocks:0}];
    }

    function mockAudit(state, query, body) {
        const now = Date.now();
        if (body) state.auditExpiry=body.operation==='start'?Math.floor(now/1000)+body.seconds:0;
        const base = {enabled:true,state:'ready',written:15,dropped:0,queued:0,capacity:4096,failures:0};
        const sources = [{...base,node:'dashboard/127.0.0.1:18080',token:'dashboard'},
            {...base,node:'proxy/127.0.0.1:19000',token:'demo',expires_at:state.auditExpiry||0}];
        const records = [{id:'admin-1',kind:'admin',node:sources[0].node,at_ms:now-5000,user:'shared-xauth',ip:'127.0.0.1',
            operation:'PUT /api/topom/proxy/qps-limit',outcome:'ok',code:'200',before:'qps=100',after:'qps=500',duration_us:1200},
            {id:'r1',kind:'request',node:sources[1].node,at_ms:now-10142,user:'demo',ip:'192.0.2.1',operation:'SET',db:2,write:true,
                key_id:'94c8cbc53415950b6f2fc725fb75157b',key_count:1,slot:125,outcome:'ok',client_id:'6',duration_us:256}];
        return {sources,records:records.filter(r=>['user','kind','ip','operation','key_id'].every(k=>!query.get(k)||query.get(k)===r[k]))};
    }

    function mockTrace(state, body) {
        const at = Date.now();
        if (body) {
            state.trace = body.operation === 'stop' ? null : {sample_every:body.sample_every,seconds:body.seconds,command:body.match.command,at};
        }
        const t=state.trace;
        const on=!!t && t.at+t.seconds*1000>at;
        const id=t ? '1eab947ce105941cd19cc099bb285a3a' : '';
        const address='127.0.0.1:19000';
        return {at,responded:1,active:on?1:0,comparable:on,capture_id:id,proxies:[{address,token:'demo',sample_every:t?.sample_every,active:on,
            status:on?'active':t?'expired':'disabled',selected:t?1:0,accepted:t?1:0,expires_at:t?t.at+t.seconds*1000:0,capture_id:id,dropped:0,overwritten:0}],
            records:!t?[]:[{capture_id:id,proxy:address,sequence:1,client_id:'51',user:'demo',key_count:2,key_slot:132,group:1,
                key_id:'979c5dc378bc1337bcf8f33333f9ff00',source_id:'3cc207f09c388433',input:121,output:2048,
                command:t.command || 'MGET',at_ms:t.at,total_us:517,route_us:22,queue_us:10,roundtrip_us:375,ordered_wait_us:100,write_us:10,
                outcome:'ok',backend:'127.0.0.1:6379',db:0,branches:2}]};
    }

    function sampleFinding(state) {
        const cases={
            'hotspot':['warning','热点','hot_slot','slot 34','采样窗口内读取 52,000 次','对照相邻 slot 的访问量和键指纹。'],
            'lag':['warning','复制','replica_lag','Group 2','复制链路在线，副本落后 64 MiB','核对上游、复制历史与连续位点，暂停故障提升。'],
            'failover':['critical','高可用','sentinel_mismatch','Group 1','Sentinel 报告的主库与拓扑不符','先隔离原主库并核对真实角色。'],
            'proxy-down':['unknown','入口','missing_sample',state.proxies[0]?.proxy_addr,'管理端连接被拒绝','从应用网络核对业务端口。'],
            'rebalance':['notice','slot 迁移','slots_migrating','slot','迁移中 8 个，等待中 12 个','核对当前批次后再生成新计划。'],
            'backup-stale':['warning','备份','backup_stale','备份目录','最早快照超过 36 小时','重新生成并验证快照。'],
            'migration-diff':['warning','迁移','check_diff','迁移任务','缺少 1 个键，1 个键过期时间不符','复核写入冻结与差异记录。']
        };
        if (!cases[scenario]) return;
        const [level,area,code,resource,evidence,advice]=cases[scenario];
        return {level,area,code,resource,evidence,advice};
    }

    function fixtureReport(state,v){
        if (!walkthrough && scenario!=='partial') return v;
        const partial=scenario==='partial';
        const servers=state.groups.reduce((n,g)=>n+g.servers.length,0);
        const lost=partial?2:Object.values(state.proxyIssues).filter(x=>x==='error').length;
        const samples=Math.max(0,state.proxies.length-lost);
        Object.assign(v.coverage,{proxies:state.proxies.length,proxy_samples:samples,servers,server_samples:Math.max(0,servers-(partial?1:0)),
            groups:state.groups.length,primary_samples:Math.max(0,state.groups.length-(partial?1:0)),snapshot_at:v.at-2,pending:scenario==='rebalance'?20:0});
        v.monitor.metrics.monitor_coverage=samples;
        if (partial) return v;
        const finding=sampleFinding(state);
        v.findings=finding?[finding]:[];
        v.level=finding?.level||'ok';
        for (const k of Object.keys(v.totals)) v.totals[k]=k===v.level?1:0;
        v.monitor.alerts.firing=Object.keys(mockAlerts(state).active).length;
        if(scenario==='lag')v.monitor.metrics.lag_bytes=67108864;
        return v;
    }

    function mockAlerts(state, body) {
        const at = Math.floor(Date.now()/1000);
        const rule = {id:'memory', scope:'group', metric:'memory_percent', severity:'warning', op:'ge', threshold:85, for_seconds:120, repeat_seconds:1800};
        const v = state.alerts ||= {status:'ready', revision:1, at, rules:{memory:rule}, silence:{}, active:{memory:{id:1, rule_id:'memory', resource:'group/1',
            metric:rule.metric, value:93, severity:'warning', since:at-210, fired:at-90,
            guide:{title:'组内存使用率',unit:'%',condition:'memory_percent ≥ 85，持续 120 秒',advice:'先检查主库余量和淘汰，再对照热点与容量趋势。',page:'groups/1'}}}, history:[], templates:[rule,{id:'failover',severity:'info',event:'primary'}],
            events:['primary','restart','offline'],scopes:['group','server','proxy','cluster'],channels:['oncall']};
        if (walkthrough && !v.initialized) {
            v.initialized=true;
            v.active={};
            const event=sampleFinding(state);
            if (event) {
                const m={lag:['group','lag_bytes','group/2',67108864,'groups/2'],failover:['group','sentinel_mismatch','group/1',1,'groups/1'],
                    'proxy-down':['proxy','online','proxy/'+state.proxies[0]?.proxy_addr,0,'proxies'],
                    'backup-stale':['cluster','backup_stale','cluster/total',3,'analysis/backup']}[scenario];
                if(m){
                    const [scope,metric,resource,value,page]=m;
                    const threshold=scenario==='lag'?33554432:scenario==='proxy-down'?1:0;
                    const op=scenario==='proxy-down'?'lt':'gt';
                    v.rules={demo:{...rule,id:'demo',scope,metric,threshold,op}};
                    v.active.demo={id:1,rule_id:'demo',resource,metric,value,severity:'warning',since:at-210,fired:at-90,
                        guide:{title:event.area,condition:metric+' '+op+' '+threshold,advice:event.advice,page}};
                }
            }
        }
        if (body) {
            if (body.expected_revision !== v.revision) fail(409,'alert revision changed');
            if (body.op === 'save') v.rules[body.rule.id]=body.rule;
            if (body.op === 'delete') delete v.rules[body.id];
            if (body.op === 'silence') v.silence[body.id]=body.until;
            if (body.op === 'ack') { const active=Object.values(v.active).find(x=>x.id===body.id||x.id===body.incident)||Object.values(v.active)[0]; if(active)active.ack=at; }
            v.history.unshift({action:body.op,rule_id:body.id||body.rule?.id||'memory',at,delivery:'local',seq:++v.revision});
        }
        return angular.copy(v);
    }

    function mockPace(s,body){
        const off={mode:'off',parallel:2,min_us:1000,max_us:100000,utc_offset_minutes:480,start_minute:0,end_minute:0,slow_p99_us:5000,pause_p99_us:20000,pause_error_percent:3,min_samples:50};
        const v=s.pace||={revision:0,history:[],config:off};
        if(body){
            if(body.expected_revision!==v.revision)fail(409,'stale revision');
            const config=body.config||v.history.find(h=>h.revision===body.rollback)?.rules;
            if(!config)fail(409,'no revision');
            v.history.unshift({rules:v.config,revision:v.revision});
            v.config=config;v.revision++;
        }
        const mode=v.config.mode;
        return {...v,sample:{coverage:2,proxies:2,p99_us:9000,error_percent:0,at:Math.floor(Date.now()/1000)},reason:'slow',
            effective_reason:mode==='adaptive'?'slow':mode,effective_delay_us:mode==='adaptive'?2000:mode==='fixed'?v.config.min_us:0,
            effective_parallel:mode==='adaptive'?1:2,parallel:1,delay_us:2000};
    }

    function mockBalance(query,state){
        const mode=query.get('mode'), weighted=mode==='weighted';
        const load=(slots,qps)=>({slots,qps,bytes_per_second:qps*300});
        const target=weighted?512:mode==='qps'?500:150000;
        const plan={mode,limit:+query.get('limit'),groups:[
            {id:1,weight:1,target,before:load(513,800),after:load(512,650)},
            {id:2,weight:1,target,before:load(511,200),after:load(512,350)}],
            before_peak:weighted?513/512:1.6,after_peak:weighted?1:1.3,before_score:0.36,after_score:0.09,
            moves:[{slot:21,from:1,to:2,...load(1,150)}],dominant_slot:weighted?undefined:17};
        if(['capacity','composite'].includes(mode)){
            const at=Math.floor(Date.now()/1000), unit=2**30;
            const evidence=plan.groups.map(g=>({id:g.id,state:'ready',used_bytes:(g.id===1?8:3)*unit,capacity_bytes:12*unit,snapshot_at:at-600}));
            plan.has_capacity=true;plan.transfer_bytes=unit;plan.moves[0].memory_bytes=unit;
            plan.groups.forEach((g,i)=>{g.target=5.5*unit;g.before.memory_bytes=evidence[i].used_bytes;g.after.memory_bytes=(i===0?7:4)*unit;});
            delete plan.dominant_slot;
            state.balance={status:'ready',plan,evidence,expires:at+90,ticket:'preview-demo'};
            return state.balance;
        }
        return {plan,status:'ready',proxies:2,responded:2,seconds:60,unassigned_bps:30,capture:weighted?'':'example',hot_key_slot:weighted?undefined:17};
    }

    function mockCapacity(query) {
        const at=Math.floor(Date.now()/1000),unit=2**30,target=+query.get('target'),days=+query.get('days'),remove=+query.get('remove');
        const groups=[1,2].map(id=>{
            const used=id===1?8:4,rate=id===1?0.5:0;
            return {id,slots:512,status:'ready',trend:rate?'growing':'stable',percent:used*100/12,used_bytes:used*unit,capacity_bytes:12*unit,
                qps:1000/id,fit:1,days_to_full:rate?(12-used)/rate:null,growth_per_day:unit*rate,
                points:Array.from({length:25},(_,i)=>[at-(24-i)*3600,(used-rate*(24-i)/24)*unit])};
        });
        const cap=remove?12:24;
        return {groups,remove,days,at,target_percent:target,memory_peak_ratio:1.33,qps_peak_ratio:1.33,traffic:'ready',complete:2,predicted:2,
            remaining_bytes:cap*unit,current_gap_bytes:Math.max(0,12*100/target-cap)*unit,forecast_gap_bytes:Math.max(0,(12+0.5*days)*100/target-cap)*unit,
            risk:remove?'exhausted':(12+0.5*days)*100/target>cap?'future':'within',hot:[{slot:17,group:1,key_qps:777,bytes_per_second:1504537}]};
    }

    function mockHistory(query) {
        const now = Math.floor(Date.now()/1000);
        if (query.get('format')==='csv') return 'timestamp,scope,resource,metric,value,period\n' + new Date().toISOString() + ',cluster,total,qps,200,current\n';
        const scope = query.get('scope'), metric = query.get('metric');
        const names = scope === 'cluster' ? ['total'] : scope === 'proxy' ? ['10.0.0.1:19000', '10.0.0.2:19000'] : ['1','2'];
        const to = +query.get('to') || now;
        const from = +query.get('from') || to - ({'5m':300,'1h':3600,'6h':21600,'1d':86400,'7d':604800,'30d':2592000}[query.get('range')] || 3600);
        const offset = {day:86400, week:604800, previous:to-from}[query.get('compare')] || 0;
        const points = (k,shift) => Array.from({length:25},(_, i) => [Math.floor(from+(to-from)*i/24)-shift, Math.round(200 + Math.sin(i/3+k)*38 + k*71 - (shift ? 20 : 0))]);
        const rows = names.filter(x => !query.has('name') || query.getAll('name').includes(x)).map((name,i) => {
            const p = points(i,0);
            return {name, points:p, last:p.at(-1)[1], peak:Math.max(...p.map(x=>x[1])), compare:offset ? points(i,offset) : []};
        }).sort((a,b)=>b.peak-a.peak);
        return {scope, metric, enabled:true, status:'ready', from, to, offset, step:(to-from)/24, names, metrics:[metric,'qps','connections','used_bytes'],
            frames:800, bytes:1393043, budget:268435456, oldest:now-604800, latest:now, rows,
            events:[{at:Math.floor((from+to)/2),kind:'primary',resource:'group/1',detail:'10.2.0.2:6379'}]};
    }

    function mockTasks(state,body){
        const now=Math.floor(Date.now()/1000);
        const tasks=state.tasks ||= [{id:'sample-001',kind:'policy-sync',user:'demo',state:'review',version:3,progress:50,due:now,attempt:1,
            log:[{at:now,message:'Core 已重启，需核对执行结果'}]}];
        if(body){
            if(body.action==='create')tasks.unshift({...body.spec,id:body.id,user:'demo',due:body.spec.at||now,progress:0,version:1,
                attempt:0,state:'queued',log:[{at:now,message:'已排队'}]});
            else {
                const t=tasks.find(t=>t.id===body.id);
                if(!t||body.version!==t.version)fail(409,'task changed');
                t.state={retry:'queued',ack:'closed',cancel:'canceled'}[body.action];t.version++;
            }
        }
        return {tasks,rollout:true,status:'ready',limit:2,policies:{parameters:{revision:1,digest:'e'.repeat(64)}},
            proxies:state.proxies.map(p=>({token:p.token,address:p.proxy_addr})),
            observed:[{kind:'rdb',id:'analysis-demo',state:'running',progress:48,updated:now,detail:'已读取 362 个对象'}]};
    }

    function mockPeerTLS(state,proxy,q){
        const now=Date.now(),profiles=[{scope:'backend',enabled:true,generation:'current',trust:'c'.repeat(64),client:{mutual:true,expires_at_ms:now+45*86400000,sha256:'d'.repeat(64)}},{scope:'sentinel',enabled:false}];
        if(proxy)profiles.push({scope:'mirror',enabled:false});
        if(!q)return {profiles};
        const candidate={...profiles[0],generation:'new',client:{...profiles[0].client,sha256:'e'.repeat(64)}};
        if(q.action==='reload'){
            if(q.confirm!=='RELOAD'||q.proof!=='test-proof'||!q.checked_at)fail(400,'missing proof');
            profiles[0]=candidate;
        }
        return {profiles,candidate,ready:true,applied:q.action==='reload',checked_at:Math.floor(now/1000),proof:'test-proof',
            probes:[{address:'127.0.0.1:6379',status:'ok',protocol:'TLS 1.3',server:{expires_at_ms:now+11*86400000,sha256:'f'.repeat(64)}}]};
    }

    function mockFunctionLibraries(state,q){
        const hash='a'.repeat(64);
        const v=state.functionLibraries??={enabled:true,backfill:true,revision:1,topology:'mock',targets:{shop:{default:hash}},
            versions:[{revision:1,updated_at:Math.floor(Date.now()/1000)-300,name:'shop',action:'publish',hash,all:true}],
            nodes:[0,1].map(i=>({group:1,index:i,address:'127.0.0.1:'+(6379+i),role:i?'replica':'primary',status:'ok',run_id:'run-'+i,libraries:{shop:{engine:'LUA',hash,functions:1}}}))};
        if(!q)return angular.copy(v);
        if(q.expected_revision!==v.revision||q.topology!==v.topology||q.confirm!==q.action.toUpperCase()||!q.nodes.length)fail(400,'refresh');
        const name=q.name,groups=q.nodes.map(n=>n.group),t=v.targets[name]??={};
        const digest=q.action==='rollback'?v.versions.find(b=>b.revision===q.rollback).hash:
            q.action==='remove'?'-':q.action==='repair'?(t.groups?.[1]||t.default):(v.revision%2?'b':'a').repeat(64);
        if(q.action!=='repair'){
            if(q.all)v.targets[name]={default:digest};
            else{t.groups??={};for(const id of groups)t.groups[id]=digest;}
            v.versions.unshift({revision:++v.revision,updated_at:Math.floor(Date.now()/1000),name,action:q.action,hash:digest,all:q.all,groups});
        }
        for(const n of v.nodes){
            if(digest==='-')delete n.libraries[name];
            else n.libraries[name]={engine:'LUA',hash:digest,functions:1};
        }
        return {complete:true,nodes:angular.copy(v.nodes),revision:v.revision};
    }

    function mockValkeyParameters(state,body){
        const definitions={hz:{type:'numeric',default:'10',unit:'Hz',category:'调度'},'hotkeys-top-k':{type:'numeric',default:'0',unit:'',category:'热点'}};
        const metadata={hz:{range:['1','500'],flags:[]},'hotkeys-top-k':{range:['0','1000'],flags:[]}};
        const v=state.valkeyParameters??={definitions,revision:0,topology:'mock',batches:[],
            nodes:[0,1].map(i=>({group:1,index:i,address:'127.0.0.1:'+(6379+i),role:i?'replica':'primary',status:'ok',
                version:'9.2.2',run_id:'server-'+i,metadata,target:{},current:{hz:i?'20':'10','hotkeys-top-k':'0'}}))};
        if(!body)return angular.copy(v);
        const changes=body.nodes.map(row=>{
            const n=v.nodes[row.index], {group,index,address}=n;
            const after=body.values||v.batches.find(b=>b.revision===body.rollback).changes.find(d=>d.address===address).before;
            Object.assign(n.target,after);
            Object.assign(n.current,after);
            return {group,index,address,before:row.before,after};
        });
        v.batches.unshift({revision:++v.revision,updated_at:Math.floor(Date.now()/1000),changes,rewrite:body.rewrite});
        return {revision:v.revision,complete:true,nodes:changes.map(d=>({...d,status:'ok'}))};
    }

    function mockParameters(state,body) {
        const {proxies,...view}=mockPolicy(state,'parameters',body);
        const definitions=[
            {component:'proxy',category:'连接',name:'session_max_pipeline',default:'10000',unit:'请求',min:1,max:1000000,activation:'new_session',description:'新连接允许积压的请求数。'},
            {component:'proxy',category:'连接',name:'proxy_max_clients',default:'1000',unit:'连接',min:1,max:1000000,activation:'new_session',description:'新连接准入上限。'},
            {component:'proxy',category:'缓存',name:'hot_key_cache_max_bytes',default:'0',unit:'B',activation:'restart',description:'缓存字节上限。'},
            {component:'dashboard',category:'slot 迁移',name:'migration_parallel_slots',default:'100',min:1,max:1024,unit:'slot',activation:'new_batch',description:'slot 迁移并行度。'},
            {component:'valkey',category:'引擎',name:'maxmemory',default:'',unit:'B',activation:'readonly',description:'已有 INFO 数据。'}
        ];
        const node=(component,address,token)=>{
            const startup=Object.fromEntries(definitions.filter(d=>d.component===component).map(d=>[d.name,d.default]));
            const current={...startup};
            for (const r of view.rules) {
                if (r.component===component && !r.template && (!r.targets?.length||r.targets.includes(token))) {
                    for (const [k,v] of Object.entries(r.values)) current[k]=String(v);
                }
            }
            return {component,address,token,startup,current,target:current,revision:view.revision,status:'ready',drift:[]};
        };
        const nodes=proxies.map(p=>node('proxy',p.address,p.token));
        const inconsistent=definitions.filter(d=>d.component==='proxy'&&new Set(nodes.map(n=>n.current[d.name])).size>1).map(d=>d.name);
        nodes.push(node('dashboard','127.0.0.1:18080'),{component:'valkey',address:'127.0.0.1:6379',current:{maxmemory:'1073741824'},status:'ready'});
        return {...view,definitions,nodes,inconsistent};
    }

    function mockPolicy(state, kind, body) {
        state.policies = state.policies || {};
        let v = state.policies[kind] || {kind, revision: 0, rules: [], history: []};
        if (body) {
            if (body.expected_revision !== v.revision) fail(409, 'policy changed');
            if (!body.retry) {
                const {history, ...prev} = v;
                const rules = body.rules || history.find(h => h.revision === body.rollback).rules;
                v = state.policies[kind] = {kind, revision: v.revision + 1, updated_at: Math.floor(Date.now()/1000),
                    rules, history: [prev, ...history].slice(0, 8)};
            }
        }
        return {...v, proxies: state.proxies.map(p => ({
            token: p.token, address: p.proxy_addr, status: 'ready', revision: v.revision,
            replicas:kind==='read-routing'?[{group:1,address:'127.0.0.1:6381',state:'ready',local:true,lag_bytes:15,reads:2,weight_percent:50,failures:1}]:undefined,
            counters: v.rules.filter(r => !r.disabled && (!r.targets?.length || r.targets.includes(p.token)))
                .map(r => ({id:r.id,matched:3,rejected:0,would_reject:0,reads:kind==='read-routing'?{primary:1,replica:2,local:2,fallback:1,reduced:1}:undefined,automatic:kind==='auto-cache'?{
                    state:r.mode==='observe'?'observe':'active',eligible:0,admitted:0,would_admit:0,retired:0,writes:0,hits:0,too_large:0
                }:undefined}))
        }))};
    }

    function mockCacheRules(state, body) {
        if (!state.cacheRules) {
            state.cacheRules = {revision: '0', proxies: [0,1].map(i => ({token: i ? 'peer':'demo', address: '127.0.0.1:' + (19000+i), revision: '0',
                status: 'ready', max_bytes: 65536, broadcast: true, databases: 16, rules: [], history: [],
                usage:{entries:1,max_entries:1024,resident_bytes:640,budget_bytes:4194304,budget_rejected:0,served_keys:80,served_bytes:4000,avoided_requests:45}}))};
        }
        const view = state.cacheRules;
        const now = Date.now();
        const update = p => { p.revision = view.revision = String(Number(view.revision) + 1); };
        const finish = (p,r,status) => {
            p.rules = p.rules.filter(x => x.id !== r.id);
            p.history.unshift({...r, status});
            update(p);
        };
        view.proxies.forEach(p => {
            p.status = 'ready';
            delete p.cleared;
            p.rules.filter(r => r.expires_ms <= now).forEach(r => finish(p,r,'expired'));
        });
        let targeted = 0;
        if (body) {
            if (body.expected_revision !== view.revision) fail(800, '规则已变更，请刷新');
            let original = view.proxies.flatMap(p => p.rules).find(r => r.id === body.id);
            if (body.operation === 'add') {
                if (!body.accept_stale || !body.key_base64 || body.db >= 16) fail(800, '请检查规则');
                original = {id: String(now), status: 'active', fingerprint: body.fingerprint, slot: 34, db: body.db,
                    expires_ms: now + body.seconds * 1000, ttl_ms: body.ttl_ms, hits: 0, misses: 0, hit_bytes: 0, stores: 0, invalidations: 0, skipped: 0};
            }
            for (const p of view.proxies) {
                if (body.target !== 'all' && body.target !== p.token) continue;
                const r = p.rules.find(x => x.id === body.id);
                if (body.operation === 'renew' && !r) continue;
                targeted++;
                p.status = 'confirmed';
                if (body.operation.startsWith('clear_')) {
                    if (!body.confirm_clear) fail(800,'未确认');
                    p.cleared={removed:p.usage.entries,bytes:p.usage.resident_bytes};
                    p.usage.entries=p.usage.resident_bytes=0;
                    update(p);
                } else if (body.operation === 'add' || body.operation === 'expand') {
                    if (r) { p.status = 'unchanged'; continue; }
                    p.rules.push({...original});
                    update(p);
                } else if (body.operation === 'renew') {
                    r.ttl_ms = body.ttl_ms;
                    r.expires_ms = now + body.seconds * 1000;
                    update(p);
                } else if (r) finish(p,r,'revoked');
            }
        }
        const batches = new Map();
        for (const r of view.proxies.flatMap(p => p.rules)) {
            if (!batches.has(r.id)) batches.set(r.id, {...r, nodes:0});
            batches.get(r.id).nodes++;
        }
        return {...view, batches:[...batches.values()], targeted, confirmed:targeted};
    }

    function mockTraffic(state, query) {
        const now = Date.now();
        const policy = state.traffic || {start: now - 60000, sample_every: 1, seconds: 300};
        const on = !!policy.sample_every;
        const active = on && now < policy.start + 1000 * policy.seconds;
        const count = (reads = 0, writes = 0) => ({
            reads, writes, cache_hits: 0, nil_reads: 0, input: 24 * (reads + writes), output: 74 * reads + 5 * writes,
            max_request: 24, max_reply: reads ? 74 : 5, errors: 0, string_reads: reads
        });
        const groups = (walkthrough?state.groups.map(g=>g.id):[1, 2]).map(group => ({group, ...count(), slots: walkthrough?state.slots.filter(x=>x.group_id===group).length:512, active_slots: 0, busiest: -1, busiest_visits: 0}));
        const totals = {...count(), requests: 0, unassigned_input: 0, unassigned_output: 0, replacements: 0};
        const slots = Array.from({length: 1024}, (_, id) => {
            const g = walkthrough?(groups.find(g=>g.group===state.slots[id]?.group_id)||groups[0]):groups[id >> 9];
            const reads = !on ? 0 : id === 34 ? (scenario==='hotspot'?52000:4200) : id % 29 ? id % 149 : 710;
            const writes = !on || id === 34 ? 0 : id % 31;
            const row = {id, group: g.group, ...count(reads, writes), p99_us: 150 + reads, samples: reads + writes};
            ['reads', 'writes', 'input', 'output'].forEach(k => { g[k] += row[k]; totals[k] += row[k]; });
            if (row.samples) { g.active_slots++; }
            if (row.samples > g.busiest_visits) { g.busiest = id; g.busiest_visits = row.samples; }
            totals.requests += row.samples;
            return row;
        });
        totals.sampled = totals.requests;
        const owner = {user: 'orders', db: 1, command: 'GET'};
        const key = {...slots[34], source_token: state.proxies[0]?.token, id: 'a2c9bc19871fabcd', slot: 34, owner, db: 1, max_us: 2512, suggestion: 'cache_candidate'};
        return {
            capture_id: 'sample', large_requests: on ? [{...owner, keys:1, at_ms:now, input:24, output:74, slot:34, proxy:'127.0.0.1:19000'}] : [],
            large_replies: on ? [{...owner, keys:1, at_ms:now, input:24, output:74, slot:34, proxy:'127.0.0.1:19000'}] : [],
            at_ms: now, active: active ? 1 : 0, responded: 1, collecting_nodes: 1, comparable: active, topology: '10c3ccab114a',
            sample_every: policy.sample_every, window: Number(query.get('window')), slots, groups, totals, series: [{...totals, start: Math.floor(policy.start / 1000)}],
            keys: on ? [key] : [], clients: on ? [{...owner, ...count(slots[34].reads), requests: slots[34].reads}] : [],
            proxies: [{memory: state.memory, address: '127.0.0.1:19000', status: active ? 'active' : on ? 'expired' : 'off', requests: totals.requests, dropped: 0,
                sample_every: policy.sample_every, topology_version: 1024, start_ms: policy.start, end_ms: now, expires_ms: policy.start + 1000 * policy.seconds}],
            nodes: [{group: 1, address: '127.0.0.1:6379', role: 'primary', status: 'ok', top_k: 20, sample_percent: 10,
                window_seconds: 5, collected_ms: now, stale_ms: now + 10000, stats_ms: now, used_bytes: 2200000, keys: [{id: key.id, db: 1, slot: 34, qps: 74}]}]
        };
    }

    function mockSessions(state, query) {
        return state.proxies.filter(p => !query.get('target') || query.get('target') === p.token).map(p => {
            const sessions = Array.from({length: 47}, (_, i) => ({
                id: i + 1, address: '10.3.0.' + (i % 3 + 1) + ':' + (36000 + i), ip: '10.3.0.' + (i % 3 + 1),
                user: i % 2 ? 'reader' : 'writer', command: i % 2 ? 'GET' : 'SET', db: i % 3,
                name: 'service-' + i, library: 'go-redis', version: '9',
                requests: 100000 + i, age: 1000, idle: i * 2, qps: i === 0 ? 210 : 0, input: 42390, output: 420341, pending: i % 5
            })).filter(r => !(state.closedSessions || []).includes(p.token + '/' + r.id));
            const rows = sessions.filter(r => ['ip', 'user', 'db', 'command'].every(k =>
                !query.has(k) || String(r[k]) === (k === 'command' ? query.get(k).toUpperCase() : query.get(k))) && r.idle >= Number(query.get('idle')));
            const counts = new Map();
            rows.forEach(r => {
                const label = r[query.get('group') || 'ip'];
                const g = counts.get(label) || {label, count: 0, qps: 0, input: 0, output: 0, pending: 0};
                for (const k of ['qps', 'input', 'output', 'pending']) g[k] += r[k];
                g.count++;
                counts.set(label, g);
            });
            const order = query.get('sort');
            const score = r => order === 'bytes' ? r.input + r.output : r[order] || 0;
            rows.sort((a, b) => score(b) - score(a));
            const n = Number(query.get('size')), start = (Number(query.get('page')) - 1) * n;
            const current = rows.slice(start, start + n);
            const active = sessions.some(r => r.id === 1) ? 1 : 0;
            const leases = current.filter(r => r.id === 1).map(r => ({
                session: r.id, purpose: 'cross_slot', address: '10.20.1.1:6379', user: r.user, db: r.db,
                state: 'ready', age: 1, idle: 0, user_count: 1, node_count: 1
            }));
            return {token: p.token, address: p.proxy_addr, boot: p.token, can_close: true, status: 'ready', total: sessions.length, matched: rows.length,
                dedicated: {limit: 256, per_user: 64, per_node: 128, idle_seconds: 120, active, created: 32, rejected: 0,
                    expired: 3, failed: 0, invalidated: 1, matched: leases.length, rows: leases},
                new_connections: 23, sources: [{ip: '10.3.0.1', count: 23}],
                rows: current, groups: [...counts.values()]};
        });
    }

    function mockLatency(state) {
        const now = Math.floor(Date.now() / 1000);
        const p = state.latency || {sample_every: 100, slow_us: 5000, seconds: 300, start: now - 60};
        const on = p.sample_every > 0;
        const active = on && (p.start + p.seconds > now);
        const dist = us => ({samples: 2371, p50_us: Math.round(us / 4), p95_us: Math.round(us * 0.7), p99_us: us, p999_us: us * 2, max_us: us * 4});
        const stages = {total: dist(1820), route: dist(37), queue: dist(186), roundtrip: dist(1460), ordered_wait: dist(239), write: dist(118)};
        const address = '127.0.0.1:19000';
        const backend = '127.0.0.1:6379';
        return {
            at: now, responded: 1, active: active ? 1 : 0, comparable: true, stages: on ? stages : {},
            error_sources: on ? 1 : 0, error_counts: on ? {WRONGTYPE:3, NOAUTH:1} : {},
            errors: on ? [{command:'GET', code:'WRONGTYPE', count:3, samples:120}, {command:'SET', code:'NOAUTH', count:1, samples:40}] : [],
            outcomes: on ? {ok: 2350, local_ok: 21, backend_error:3, local_error:1} : {}, commands: on ? {GET: dist(1643), SET: dist(2451)} : {},
            groups: on ? {'Group 1': stages.total} : {}, backends: on ? {[backend]: stages.total} : {},
            proxies: [{...p, address, error_counts: on ? {WRONGTYPE:3, NOAUTH:1} : {}, expires_at: on ? p.start + p.seconds : 0, summary: on ? stages.total : {samples: 0},
                status: active ? 'active' : on ? 'expired' : 'off', dropped: 0, window_start: on ? p.start : 0, window_end: on ? now : 0}],
            engines: [{address: backend, group: 1, role: 'primary', status: 'ok', ping_us: 225, execution: {GET: 'p50=1.01,p99=5.28,p99.9=10.1'}}],
            slow: on && p.slow_us <= 5320 ? [{at_ms: now * 1000, command: 'GET', group: 1, proxy: address, backend, outcome: 'ok', branches: 1,
                db: 0, slot: 327, route_us: 35, queue_us: 171, roundtrip_us: 4800, ordered_wait_us: 125, write_us: 189, total_us: 5320}] : []
        };
    }

    function saveQPSLimit(state, data) {
        if (!data) {
            fail(800, 'missing proxy QPS limit request');
        }
        var limit = integer(data.limit, 'proxy QPS limit', 0);
        state.qps = {
            revision: state.qps.revision + 1,
            limit: limit,
            enabled: limit > 0,
            sync_status: 'ready',
            updated_at: timestamp()
        };
        return state.qps;
    }

    function addSentinel(state, address) {
        if (!address) {
            fail(800, 'missing sentinel address');
        }
        if (state.sentinels.indexOf(address) >= 0) {
            fail(800, 'sentinel ' + address + ' already exists');
        }
        state.sentinels.push(address);
        state.sentinelOutOfSync = false;
        return {};
    }

    function deleteSentinel(state, address) {
        var index = state.sentinels.indexOf(address);
        if (index < 0) {
            fail(800, 'sentinel ' + address + ' not found');
        }
        state.sentinels.splice(index, 1);
        return {};
    }

    function terminalPitr(job) {
        return job.state === 'succeeded' || job.state === 'failed' || job.state === 'cancelled';
    }

    function finishRunningPitrStep(job, status) {
        if (!job.steps.length) {
            return;
        }
        var step = job.steps[job.steps.length - 1];
        if (step.status === 'running') {
            step.status = status || 'done';
            step.finished_at = timestamp();
        }
    }

    function advancePitr(job) {
        if (terminalPitr(job)) {
            return;
        }
        job._progress = Math.min(job._progress + 1, pitrStates.length - 1);
        finishRunningPitrStep(job);
        job.state = pitrStates[job._progress];
        job.updated_at = timestamp();
        if (job.state === 'succeeded') {
            return;
        }
        var name = pitrStepNames[job._progress - 1];
        job.steps.push({name: name, status: 'running', started_at: timestamp(), finished_at: null, error: ''});
    }

    function publicPitrJob(job) {
        return {
            id: job.id,
            product_name: job.product_name,
            group_id: job.group_id,
            server_addr: job.server_addr,
            truncate_ts: job.truncate_ts,
            aof_dir: job.aof_dir || '',
            aof_manifest: job.aof_manifest || '',
            last_segment_file: job.last_segment_file || '',
            last_segment_ts_range: job.last_segment_ts_range || null,
            snapshot_dir: job.snapshot_dir || '',
            restart_kicked: !!job.restart_kicked,
            state: job.state,
            steps: job.steps,
            created_at: job.created_at,
            updated_at: job.updated_at,
            error: job.error || ''
        };
    }

    function createPitr(state, data) {
        if (!data || !data.server_addr) {
            fail(800, 'missing server_addr');
        }
        var found = findServer(state, data.server_addr);
        if (!found) {
            fail(800, 'server ' + data.server_addr + ' is not in the current product');
        }
        var active = state.pitrJobs.some(function (job) { return !terminalPitr(job); });
        if (active) {
            fail(800, 'too many running PITR jobs');
        }
        var id = 'pitr-' + (state.productIndex + 1) + '-' + String(++state.pitrSequence).padStart(3, '0');
        var truncateTs = integer(data.truncate_ts, 'truncate_ts', 1);
        var job = {
            id: id,
            product_name: state.product,
            group_id: found.group.id,
            server_addr: data.server_addr,
            truncate_ts: truncateTs,
            aof_dir: '/var/lib/kibikv/' + state.product + '/appendonlydir',
            aof_manifest: '/var/lib/kibikv/' + state.product + '/appendonlydir/appendonly.aof.manifest',
            last_segment_file: 'appendonly.aof.3.incr.aof',
            last_segment_ts_range: {min: truncateTs, max: truncateTs + 60},
            snapshot_dir: '',
            restart_kicked: false,
            state: 'pending',
            steps: [],
            created_at: timestamp(),
            updated_at: timestamp(),
            error: '',
            _progress: 0
        };
        state.pitrJobs.unshift(job);
        return {job_id: id, id: id};
    }

    function requirePitr(state, id) {
        for (var i = 0; i < state.pitrJobs.length; i++) {
            if (state.pitrJobs[i].id === id) {
                return state.pitrJobs[i];
            }
        }
        fail(800, 'PITR job ' + id + ' not found');
    }

    function cancelPitr(state, id) {
        var job = requirePitr(state, id);
        if (!terminalPitr(job)) {
            finishRunningPitrStep(job, 'skipped');
            job.state = 'cancelled';
            job.updated_at = timestamp();
        }
        return {};
    }

    function removePitr(state, id) {
        requirePitr(state, id);
        state.pitrJobs = state.pitrJobs.filter(function (job) { return job.id !== id; });
        return {};
    }

    function terminalMigration(job) {
        return job.state === 'succeeded' || job.state === 'failed' || job.state === 'stopped';
    }

    function migrationFilter() {
        return {
            allow_key_prefix: [],
            block_key_prefix: [],
            allow_db: [],
            block_db: [],
            allow_command: [],
            block_command: ['FLUSHALL', 'FLUSHDB']
        };
    }

    function migrationSlotRanges() {
        return [[0, 340], [341, 682], [683, 1023]];
    }

    function migrationStaticEndpoint(state) {
        var shards = migrationSlotRanges().map(function (range, index) {
            var group = state.groups[index];
            var master = group && group.servers.length ? group.servers[0].server : '';
            return {address: master, slots: [{start: range[0], end: range[1]}]};
        });
        return {
            kind: 'static',
            address: '',
            username: '',
            has_password: false,
            tls: false,
            shards: shards
        };
    }

    function migrationEndpoint(kind, address) {
        return {
            kind: kind,
            address: address,
            username: '',
            has_password: false,
            tls: false,
            shards: []
        };
    }

    function migrationStats(overrides) {
        return angular.extend({
            read_count: 0,
            write_count: 0,
            read_ops: 0,
            write_ops: 0,
            consistent: false,
            rdb_received_bytes: 0,
            rdb_total_bytes: 0,
            aof_lag_bytes: 0,
            shards: 3,
            consistent_shards: 0,
            phase: ''
        }, overrides || {});
    }

    // Mock 的 worker 日志按任务缓存并只追加，保证 offset / next_offset 分页与真实文件一致。
    function migrationLogText(job) {
        if (!job._log) {
            job._log = renderMigrationLog(job);
        }
        return job._log;
    }

    // 真实 worker 在启动后片刻才创建 shake.log，Manager.Logs 在此之前回退读取 console.log。
    // 新建任务的前两次日志请求按 console.log 返回，之后才切换到 shake.log。
    var migrationConsoleLogPolls = 2;

    function migrationConsoleLog(job) {
        if (!job._consoleLog) {
            job._consoleLog = [
                '2026-11-23 19:00:00.010 INFO  kibikv-shake worker started, job_id=' + job.id,
                '2026-11-23 19:00:00.015 INFO  config loaded from ' + (job.dir || '') + '/spec.json',
                '2026-11-23 19:00:00.210 INFO  redis-shake v4.8.0 starting, stdout/stderr captured to console.log',
                '2026-11-23 19:00:00.480 WARN  shake.log not created yet, waiting for the worker'
            ].join('\n') + '\n';
        }
        return job._consoleLog;
    }

    function renderMigrationLog(job) {
        var source = job.source && job.source.shards && job.source.shards.length ?
            (job.source.shards.length + ' shards') : (job.source && job.source.address ? job.source.address : 'unknown');
        var target = job.target && job.target.shards && job.target.shards.length ?
            (job.target.shards.length + ' shards') : (job.target && job.target.address ? job.target.address : 'unknown');
        var lines = [
            '2026-11-23 19:00:01.120 INFO  redis-shake v4.8.0 starting',
            '2026-11-23 19:00:01.140 INFO  job_id=' + job.id + ' mode=' + job.mode + ' name=' + job.name,
            '2026-11-23 19:00:01.980 INFO  [reader] connect ' + source,
            '2026-11-23 19:00:02.120 INFO  [writer] connect ' + target,
            '2026-11-23 19:00:02.480 INFO  [reader] bgsave triggered, waiting rdb snapshot',
            '2026-11-23 19:02:41.660 INFO  [writer] restore pipeline flushed, entries=1180000',
            '2026-11-23 19:02:42.030 INFO  [coordinator] phase=' + (job.phase || '—') + ', consistent_shards=' +
                (job.stats ? job.stats.consistent_shards : 0) + '/' + (job.stats ? job.stats.shards : 0)
        ];
        if (job.state === 'failed') {
            lines.push('2026-11-23 19:12:44.918 ERROR [writer] receive reply failed. cmd=[RESTORE ...], error=[BUSYKEY Target key name already exists.]');
        }
        return lines.join('\n') + '\n';
    }

    function seedMigrationJobs(state) {
        var prefix = 'dm-' + (state.productIndex + 1) + '-';
        var now = Date.now();
        var created = function (minutes) {
            return new Date(now - minutes * 60000).toISOString();
        };
        var staticEndpoint = migrationStaticEndpoint(state);
        var jobs = [];

        jobs.push({
            id: prefix + '001',
            name: '订单 Redis → KibiKV 集群',
            mode: 'sync',
            source: migrationEndpoint('standalone', '10.0.20.1:6379'),
            target: staticEndpoint,
            filter: migrationFilter(),
            restore_behavior: 'rewrite',
            empty_db_before_sync: false,
            state: 'running',
            phase: 'receiving rdb',
            stats: migrationStats({
                read_count: 1250000,
                write_count: 1180000,
                read_ops: 41230.5,
                write_ops: 39880.2,
                rdb_received_bytes: 2147483648,
                rdb_total_bytes: 4294967296,
                aof_lag_bytes: 73400320,
                consistent_shards: 1,
                phase: 'receiving rdb'
            }),
            reader: {
                name: 'redis-shake',
                role: 'reader',
                status: 'running',
                address: '10.0.20.1:6379',
                mode: 'sync',
                progress: {rdb_received: 2147483648, rdb_total: 4294967296}
            },
            writer: {
                name: 'redis-shake',
                role: 'writer',
                status: 'running',
                target: '3 shards',
                qps: 39880.2,
                pipeline_count_limit: 1024,
                target_redis_max_qps: 300000
            },
            pid: 51234,
            created_at: created(20),
            started_at: created(19),
            finished_at: '',
            updated_at: created(0),
            error: '',
            exit_code: 0,
            dir: '/tmp/kibikv-data-migration/jobs/' + prefix + '001',
            log_file: '/tmp/kibikv-data-migration/jobs/' + prefix + '001/shake.log',
            console_tail: '',
            _phase: 0
        });

        jobs.push({
            id: prefix + '002',
            name: '用户集群 SCAN 迁出',
            mode: 'scan',
            source: staticEndpoint,
            target: migrationEndpoint('standalone', '10.0.30.9:6380'),
            filter: migrationFilter(),
            restore_behavior: 'skip',
            empty_db_before_sync: false,
            state: 'succeeded',
            phase: 'draining',
            stats: migrationStats({
                read_count: 1284506,
                write_count: 1284506,
                read_ops: 0,
                write_ops: 0,
                consistent: true,
                shards: 3,
                consistent_shards: 3,
                phase: 'draining'
            }),
            reader: {
                name: 'redis-shake',
                role: 'reader',
                status: 'done',
                mode: 'scan',
                scanned: 1284506,
                shards: 3
            },
            writer: {
                name: 'redis-shake',
                role: 'writer',
                status: 'done',
                address: '10.0.30.9:6380',
                restored: 1284506
            },
            pid: 51288,
            created_at: created(65),
            started_at: created(64),
            finished_at: created(30),
            updated_at: created(30),
            error: '',
            exit_code: 0,
            dir: '/tmp/kibikv-data-migration/jobs/' + prefix + '002',
            log_file: '/tmp/kibikv-data-migration/jobs/' + prefix + '002/shake.log',
            console_tail: '',
            _phase: 0
        });

        jobs.push({
            id: prefix + '003',
            name: '缓存集群 → KibiKV',
            mode: 'sync',
            source: migrationEndpoint('cluster', '10.0.40.0:6379'),
            target: staticEndpoint,
            filter: migrationFilter(),
            restore_behavior: 'rewrite',
            empty_db_before_sync: true,
            state: 'failed',
            phase: 'syncing aof',
            stats: migrationStats({
                read_count: 842100,
                write_count: 839640,
                read_ops: 42160.7,
                write_ops: 41980.4,
                shards: 3,
                consistent_shards: 2,
                phase: 'syncing aof'
            }),
            reader: {
                name: 'redis-shake',
                role: 'reader',
                status: 'running',
                address: '10.0.40.0:6379',
                mode: 'sync'
            },
            writer: {
                name: 'redis-shake',
                role: 'writer',
                status: 'failed',
                target: '3 shards',
                last_error: 'BUSYKEY Target key name already exists.'
            },
            pid: 51342,
            created_at: created(180),
            started_at: created(179),
            finished_at: created(120),
            updated_at: created(120),
            error: 'receive reply failed. cmd=[RESTORE ...], error=[BUSYKEY Target key name already exists.]',
            exit_code: 1,
            dir: '/tmp/kibikv-data-migration/jobs/' + prefix + '003',
            log_file: '/tmp/kibikv-data-migration/jobs/' + prefix + '003/shake.log',
            console_tail: '2026-11-23 19:12:44.918 ERROR [writer] receive reply failed. cmd=[RESTORE "order:864210:state" 0 "..."] error=[BUSYKEY Target key name already exists.]\n' +
                'panic: restore pipeline aborted\n\n' +
                'goroutine 1 [running]:\n' +
                'main.runShake()\n' +
                '\t/opt/redis-shake/cmd/redis-shake/main.go:118 +0x2f4\n',
            _phase: 0
        });

        jobs.push({
            id: prefix + '004',
            name: '历史同步任务',
            mode: 'sync',
            source: migrationEndpoint('standalone', '10.0.20.11:6379'),
            target: staticEndpoint,
            filter: migrationFilter(),
            restore_behavior: 'rewrite',
            empty_db_before_sync: false,
            state: 'stopped',
            phase: 'draining',
            stats: migrationStats({
                read_count: 402180,
                write_count: 402180,
                read_ops: 0,
                write_ops: 0,
                consistent: true,
                shards: 3,
                consistent_shards: 3,
                phase: 'draining'
            }),
            reader: {
                name: 'redis-shake',
                role: 'reader',
                status: 'stopped',
                address: '10.0.20.11:6379',
                mode: 'sync'
            },
            writer: {
                name: 'redis-shake',
                role: 'writer',
                status: 'stopped',
                target: '3 shards'
            },
            pid: 51002,
            created_at: created(480),
            started_at: created(479),
            finished_at: created(360),
            updated_at: created(360),
            error: '',
            exit_code: 0,
            dir: '/tmp/kibikv-data-migration/jobs/' + prefix + '004',
            log_file: '/tmp/kibikv-data-migration/jobs/' + prefix + '004/shake.log',
            console_tail: '',
            _phase: 0
        });

        return jobs;
    }

    function publicMigrationJob(job, withConsoleTail) {
        var stats = angular.extend({}, job.stats || {});
        // 后端对 scan / rdb（one-shot）不返回 aof_lag_bytes。
        if (job.mode === 'scan' || job.mode === 'rdb') {
            delete stats.aof_lag_bytes;
        }
        var view = {
            id: job.id,
            name: job.name,
            mode: job.mode,
            source: job.source,
            target: job.target,
            filter: job.filter,
            restore_behavior: job.restore_behavior,
            empty_db_before_sync: !!job.empty_db_before_sync,
            target_redis_max_qps: job.target_redis_max_qps === undefined ? 300000 : job.target_redis_max_qps,
            source_reconnect_attempts: job.source_reconnect_attempts || 0,
            pipeline_count_limit: job.pipeline_count_limit === undefined ? 1024 : job.pipeline_count_limit,
            state: job.state,
            phase: job.phase,
            stats: stats,
            reader: job.reader || {},
            writer: job.writer || {},
            pid: job.pid,
            created_at: job.created_at,
            started_at: job.started_at || '',
            finished_at: job.finished_at || '',
            updated_at: job.updated_at,
            error: job.error || '',
            exit_code: job.exit_code || 0,
            dir: job.dir || '',
            log_file: job.log_file || '',
            console_file: job.console_file || (job.dir ? job.dir + '/console.log' : '')
        };
        if (withConsoleTail) {
            view.console_tail = job.console_tail || '';
        }
        return view;
    }

    function advanceMigration(job) {
        if (terminalMigration(job)) {
            return;
        }
        if (job.state === 'pending' || job.state === 'starting') {
            job.state = 'running';
            job.started_at = job.started_at || timestamp();
        }
        if (job.state !== 'running') {
            return;
        }
        if (job._phase < 0) {
            // 新建任务先展示一次 hand shaking，再进入全量阶段。
            job._phase = 0;
            job.updated_at = timestamp();
            return;
        }
        var phases = ['receiving rdb', 'syncing rdb', 'syncing aof'];
        job.phase = phases[job._phase % phases.length];
        job._phase++;
        job.stats = job.stats || migrationStats({});
        job.stats.phase = job.phase;
        job.stats.read_count = (Number(job.stats.read_count) || 0) + 96000 + job._phase * 2400;
        job.stats.write_count = (Number(job.stats.write_count) || 0) + 92000 + job._phase * 2100;
        job.stats.read_ops = (Number(job.stats.read_ops) || 38000) + 480 + (job._phase % 4) * 90;
        job.stats.write_ops = (Number(job.stats.write_ops) || 36000) + 460 + (job._phase % 3) * 85;
        job.stats.rdb_received_bytes = Math.min(
            Number(job.stats.rdb_total_bytes) || 0,
            (Number(job.stats.rdb_received_bytes) || 0) + 268435456
        );
        job.stats.aof_lag_bytes = Math.max(0, (Number(job.stats.aof_lag_bytes) || 0) - 12582912);
        job.stats.consistent = job.stats.aof_lag_bytes === 0;
        job.stats.consistent_shards = job.stats.consistent ?
            (Number(job.stats.shards) || 3) :
            Math.min((Number(job.stats.shards) || 3) - 1, (Number(job.stats.consistent_shards) || 0) + 1);
        job._log = migrationLogText(job) + timestamp() + ' INFO  [coordinator] phase=' + job.phase +
            ', read_count=' + job.stats.read_count + ', write_count=' + job.stats.write_count + '\n';
        job.updated_at = timestamp();
    }

    function requireMigration(state, id) {
        for (var i = 0; i < state.migrationJobs.length; i++) {
            if (state.migrationJobs[i].id === id) {
                return state.migrationJobs[i];
            }
        }
        fail(800, '数据迁移任务 ' + id + ' 不存在');
    }

    function isHostPort(value) {
        return /^(\[[^\]]+\]|[^:\s]+):\d+$/.test(String(value === undefined || value === null ? '' : value).trim());
    }

    // 与 pkg/migration.ValidateSlotCoverage 一致：范围合法、不重叠、完整覆盖 0-1023。
    function migrationSlotCoverageError(shards) {
        var owner = [];
        for (var sid = 0; sid < 1024; sid++) {
            owner.push(-1);
        }
        for (var i = 0; i < shards.length; i++) {
            if (!shards[i].slots.length) {
                return 'shard ' + shards[i].address + ' has no slot range';
            }
            for (var r = 0; r < shards[i].slots.length; r++) {
                var range = shards[i].slots[r];
                for (var slot = range.start; slot <= range.end; slot++) {
                    if (owner[slot] !== -1) {
                        return 'slot ' + slot + ' is owned by both ' + shards[owner[slot]].address +
                            ' and ' + shards[i].address;
                    }
                    owner[slot] = i;
                }
            }
        }
        for (var missing = 0; missing < owner.length; missing++) {
            if (owner[missing] === -1) {
                return 'slot ' + missing + ' is not covered by any shard';
            }
        }
        return '';
    }

    function validateMigrationSide(endpoint, label, isTarget) {
        if (!endpoint || typeof endpoint !== 'object') {
            fail(800, label + '配置不能为空');
        }
        if (endpoint.kind === 'codis') {
            var scope = endpoint.codis_scope || 'current';
            if (scope === 'current') {
                return;
            }
            if (scope !== 'manual') {
                fail(800, label + '的 codis_scope 必须是 current 或 manual');
            }
            if (!Array.isArray(endpoint.shards) || !endpoint.shards.length) {
                fail(800, label + '需要填写至少一个 KibiKV 分片');
            }
            var seen = {};
            var shards = endpoint.shards.map(function (shard, index) {
                var address = String(shard && shard.address || '').trim();
                if (!address) {
                    fail(800, label + '分片缺少地址');
                }
                if (!isHostPort(address)) {
                    fail(800, label + '分片 ' + index + ': ' + address + ' 不是 host:port');
                }
                if (seen[address]) {
                    fail(800, label + ': 分片地址重复 ' + address);
                }
                seen[address] = true;
                if (!isTarget) {
                    return {address: address, slots: []};
                }
                if (shard.slot_start === undefined || shard.slot_start === null ||
                    shard.slot_end === undefined || shard.slot_end === null) {
                    fail(800, label + '分片需要 slot_start 与 slot_end');
                }
                var start = integer(shard.slot_start, 'slot_start', 0, 1023);
                var end = integer(shard.slot_end, 'slot_end', 0, 1023);
                if (start > end) {
                    fail(800, label + '分片的 slot_start 不能大于 slot_end');
                }
                return {address: address, slots: [{start: start, end: end}]};
            });
            if (isTarget) {
                var coverage = migrationSlotCoverageError(shards);
                if (coverage) {
                    fail(800, label + ': ' + coverage);
                }
            }
            return;
        }
        if (endpoint.kind !== 'standalone' && endpoint.kind !== 'cluster') {
            fail(800, label + '请选择单机、Redis Cluster 或 KibiKV 集群');
        }
        if (!String(endpoint.address || '').trim()) {
            fail(800, label + '地址不能为空');
        }
        if (!isHostPort(endpoint.address)) {
            fail(800, label + '地址 ' + endpoint.address + ' 不是 host:port');
        }
    }

    function migrationJobEndpoint(state, endpoint) {
        if (endpoint.kind === 'codis') {
            var scope = endpoint.codis_scope || 'current';
            if (scope === 'current') {
                if (endpoint.expected_groups && !angular.equals(endpoint.expected_groups, migrationTopology(state).groups)) {
                    fail(800, 'KibiKV 拓扑已变化，请重新确认');
                }
                return migrationStaticEndpoint(state);
            }
            return {
                kind: 'static',
                address: '',
                username: endpoint.username || '',
                has_password: !!endpoint.password,
                tls: !!endpoint.tls,
                shards: (endpoint.shards || []).map(function (shard) {
                    var view = {address: String(shard.address || '')};
                    // 与后端一致：源端 manual 分片只有 address；目标端才带 slot 范围。
                    if (shard.slot_start !== undefined && shard.slot_start !== null &&
                        shard.slot_end !== undefined && shard.slot_end !== null) {
                        view.slots = [{start: Number(shard.slot_start), end: Number(shard.slot_end)}];
                    }
                    return view;
                })
            };
        }
        return {
            kind: endpoint.kind,
            address: String(endpoint.address || ''),
            username: endpoint.username || '',
            has_password: !!endpoint.password,
            tls: !!endpoint.tls,
            shards: []
        };
    }

    function createMigration(state, data) {
        if (!data || typeof data !== 'object') {
            fail(800, '请求内容不能为空');
        }
        var name = String(data.name === undefined || data.name === null ? '' : data.name).trim();
        if (!name) {
            fail(800, '任务名称不能为空');
        }
        if (name.length > 64) {
            fail(800, '任务名称不能超过 64 个字符');
        }
        var mode = String(data.mode === undefined || data.mode === null ? '' : data.mode).trim().toLowerCase() || 'sync';
        if (['sync', 'scan', 'rdb'].indexOf(mode) < 0) {
            fail(800, '迁移模式必须是 sync、scan 或 rdb');
        }
        var restore = String(data.restore_behavior || 'rewrite').trim().toLowerCase() || 'rewrite';
        if (['rewrite', 'skip', 'panic'].indexOf(restore) < 0) {
            fail(800, 'restore_behavior 必须是 rewrite、skip 或 panic');
        }
        validateMigrationSide(data.source, '源端', false);
        validateMigrationSide(data.target, '目标端', true);
        if (data.source.kind !== 'codis' && data.target.kind !== 'codis' &&
            String(data.source.address || '').trim().toLowerCase() ===
            String(data.target.address || '').trim().toLowerCase()) {
            fail(800, '源端与目标端地址相同，无法迁移');
        }
        var sequence = ++state.migrationSequence;
        var id = 'dm-' + (state.productIndex + 1) + '-' + String(sequence).padStart(3, '0');
        var source = migrationJobEndpoint(state, data.source);
        var target = migrationJobEndpoint(state, data.target);
        var now = timestamp();
        var qps = Number(data.target_redis_max_qps) || 0;
        var pipeline = Number(data.pipeline_count_limit) || 0;
        var job = {
            id: id,
            name: name,
            mode: mode,
            source: source,
            target: target,
            filter: data.filter || migrationFilter(),
            restore_behavior: restore,
            empty_db_before_sync: !!data.empty_db_before_sync,
            target_redis_max_qps: qps,
            source_reconnect_attempts: data.source_reconnect_attempts || 0,
            pipeline_count_limit: pipeline,
            state: 'running',
            phase: 'hand shaking',
            stats: migrationStats({
                rdb_total_bytes: 4294967296,
                shards: Math.max(1, target.shards.length || 1),
                phase: 'hand shaking'
            }),
            reader: {
                name: 'redis-shake',
                role: 'reader',
                status: 'starting',
                source: source.address || (source.shards.length + ' shards')
            },
            writer: {
                name: 'redis-shake',
                role: 'writer',
                status: 'starting',
                target: target.address || (target.shards.length + ' shards'),
                target_redis_max_qps: qps || 300000,
                pipeline_count_limit: pipeline || 1024
            },
            pid: 52000 + sequence,
            created_at: now,
            started_at: now,
            finished_at: '',
            updated_at: now,
            error: '',
            exit_code: 0,
            dir: '/tmp/kibikv-data-migration/jobs/' + id,
            log_file: '/tmp/kibikv-data-migration/jobs/' + id + '/shake.log',
            console_file: '/tmp/kibikv-data-migration/jobs/' + id + '/console.log',
            console_tail: '',
            _phase: -1,
            // 新建任务模拟 shake.log 尚未落盘，前几次日志请求由 console.log 兜底。
            _logPolls: 0
        };
        if (mode !== 'sync') {
            delete job.stats.aof_lag_bytes;
        }
        state.migrationJobs.unshift(job);
        return {id: id};
    }

    function stopMigration(state, id) {
        var job = requireMigration(state, id);
        if (!terminalMigration(job)) {
            job.state = 'stopped';
            job.phase = 'draining';
            job.stats = job.stats || migrationStats({});
            job.stats.phase = 'draining';
            job._log = migrationLogText(job) + timestamp() + ' WARN  [coordinator] stop requested, draining pipeline\n';
            job.pid = 0;
            job.exit_code = 0;
            job.finished_at = timestamp();
            job.updated_at = timestamp();
        }
        return 'OK';
    }

    function removeMigration(state, id) {
        var job = requireMigration(state, id);
        if (!terminalMigration(job)) {
            fail(800, '只能删除已结束（succeeded / failed / stopped）的迁移任务');
        }
        state.migrationJobs = state.migrationJobs.filter(function (item) { return item.id !== id; });
        return 'OK';
    }

    function migrationLog(state, id, query) {
        var job = requireMigration(state, id);
        // 与真实 Manager.Logs 一致：shake.log 已存在则优先读它，否则回退 console.log，
        // 新建任务的前 migrationConsoleLogPolls 次请求命中 console.log。
        var consoleVisible = typeof job._logPolls === 'number' &&
            job._logPolls < migrationConsoleLogPolls;
        if (typeof job._logPolls === 'number') {
            job._logPolls++;
        }
        var file = consoleVisible ? 'console.log' : 'shake.log';
        var text = consoleVisible ? migrationConsoleLog(job) : migrationLogText(job);
        var size = text.length;
        var maxBytes = queryInt(query, 'max_bytes', 0);
        if (maxBytes <= 0) {
            maxBytes = 65536;
        }
        maxBytes = Math.min(maxBytes, 1048576);
        var offset = queryInt(query, 'offset', 0);
        if (offset < 0 || offset > size) {
            // 与 Core 一致：offset 越界时从头重放，并把 offset 归零返回。
            offset = 0;
        }
        var end = Math.min(size, offset + maxBytes);
        return {
            file: file,
            text: text.slice(offset, end),
            offset: offset,
            next_offset: end,
            size: size,
            truncated: end < size
        };
    }

    function migrationTopology(state) {
        var groups = state.groups.map(function (group) {
            var slots = [];
            var start = null;
            var previous = null;
            state.slots.forEach(function (slot) {
                if (slot.group_id !== group.id) {
                    return;
                }
                if (start === null) {
                    start = slot.id;
                } else if (slot.id !== previous + 1) {
                    slots.push({start: start, end: previous});
                    start = slot.id;
                }
                previous = slot.id;
            });
            if (start !== null) {
                slots.push({start: start, end: previous});
            }
            return {
                group_id: group.id,
                master: group.servers.length ? group.servers[0].server : '',
                slot_count: slots.reduce(function (total, range) {
                    return total + range.end - range.start + 1;
                }, 0),
                slots: slots
            };
        });
        var known = {};
        state.groups.forEach(function (group) { known[group.id] = true; });
        var unassigned = state.slots.filter(function (slot) { return !known[slot.group_id]; }).length;
        var partial = scenario === 'partial';
        var missingMaster = groups.filter(function (group) {
            return !String(group.master || '').trim();
        }).length;
        return {
            groups: groups,
            unassigned_slots: unassigned,
            slot_actions: partial ? 8 : 0,
            complete: !partial && unassigned === 0 && groups.length > 0 && missingMaster === 0,
            online: true
        };
    }

    function rdbOptions(options) {
        options = options || {};
        return {
            top_n: integer(options.top_n === undefined ? 20 : options.top_n, 'top_n', 1, 100),
            prefix_separators: Array.isArray(options.prefix_separators) && options.prefix_separators.length ? options.prefix_separators.slice() : [':'],
            max_depth: integer(options.max_depth === undefined ? 3 : options.max_depth, 'max_depth', 0, 16),
            regex: options.regex || '',
            include_expired: !!options.include_expired,
            compare:!!options.compare
        };
    }

    function mockDifference(rate,ttl) {
        const now=Math.floor(Date.now()/1000);
        return {state:'different',phase:'finish',started:now-15,updated:now,source:{keys:860,nodes:1,scanned:860},target:{keys:859,nodes:3,scanned:859},
            missing:1,ttl:1,equal:858,different:2,keys_per_second:rate,ttl_tolerance_ms:ttl,
            examples:[{db:0,key:'cart:last',source_type:'string',issues:['missing']},{db:0,key:'cart:ttl',source_type:'hash',target_type:'hash',issues:['ttl']}]};
    }

    function mockBackup(state,create=false) {
        const now=Math.floor(Date.now()/1000);
        if(!state.archives)state.archives=[];
        if(!state.archives.length||create){
            const id='archive-'+(state.archives.length+1),groups=state.groups.map(g=>({id:g.id,primary:g.servers[0]?.server}));
            const files=groups.map(g=>({group:g.id,format:'VALKEY081',crc:true,sha256:'f'.repeat(64),keys:39123,size:1048576,
                collected_at:now,snapshot_at:now-g.id*60,off_slot:0,uploaded:create||g.id!==2,upload_error:!create&&g.id===2?'S3 upload failed':''}));
            state.archives.unshift({id,revision:1,state:create?'done':'failed',operation:'collect',scheduled:!create,created_at:now,updated_at:now,groups:files.length,collected:files.length,
                uploaded:files.filter(f=>f.uploaded).length,bytes:files.length*1048576,skew_seconds:120,s3:true,manifest:create,location:'s3://kibikv-test/demo/'+id+'/',
                error:create?'':'S3 upload failed',files,issues:create?['skew']:['skew','s3_incomplete'],topology:{groups,slots:Array.from({length:1024},(_,i)=>i%3+1)}});
        }
        if(walkthrough&&!create&&state.archives.length===1&&!state.archives[0].initialized) {
            const s=state.archives[0];
            const expired=scenario==='backup-stale';
            Object.assign(s,{initialized:true,manifest:true,state:'done',uploaded:s.groups,error:'',issues:expired?['stale','skew']:['skew']});
            for (const f of s.files) {
                f.uploaded=true; f.upload_error='';
                if (expired) f.snapshot_at-=172800;
            }
        }
        const candidate=state.archives.find(x=>!x.only_group&&x.state==='done'&&x.manifest);
        const oldest=candidate&&Math.min(...candidate.files.map(x=>x.snapshot_at));
        const readiness={sampled_unix:now,topology_stable:true,groups:state.groups.length,fresh:state.groups.length,pitr:'check_local',
            drills:state.drills||[],point:candidate&&{id:candidate.id,oldest_snapshot:oldest,age_seconds:now-oldest,skew_seconds:candidate.skew_seconds,
                coordinated:!!candidate.coordinated,remote_manifest:true,readback_at:candidate.operation==='verify'?candidate.verified_at:0}};
        const stale=candidate?.files.filter(f=>now-f.snapshot_at>129600).map(f=>f.group)||[];
        if (stale.length) readiness.fresh-=stale.length;
        return {readiness,stale,enabled:true,available:true,snapshot_enabled:true,coordinated_enabled:true,coordinated_max_groups:8,pause_ms:3000,rewrite_enabled:true,restore_enabled:true,restore_product:'source-demo',target_product:'restore-demo',restore:state.restore,topology_digest:'mock',parallel:2,in_window:true,targets:state.archives[0].topology.groups,interval_seconds:86400,next_at:now+3600,stale_after:129600,retention_days:7,source:'remote',s3:true,
            used:state.archives.reduce((n,s)=>n+s.bytes,0),budget:1099511627776,sets:state.archives};
    }

    function rdbCatalog(state) {
        const groups=state.groups.map(g=>({id:g.id,primary:g.servers[0]?.server}));
        const now=Math.floor(Date.now()/1000);
        const jobs=groups.filter(g=>g.primary).map(g=>({job:'snapshot-'+g.id,group:g.id,status:'done',source:'remote-http:'+g.primary+'/dump.rdb',origin:'primary',
            snapshot_at:now-g.id*60,created_at:now-15,analyzed_at:now-13,keys:1000,size:1048576,persistent:678,index_status:'ready'}));
        jobs.push(...jobs.map(j=>({...j,job:'previous-'+j.group,source:'前期快照 '+j.group,snapshot_at:j.snapshot_at-86400,created_at:j.created_at-86400,size:917504})));
        for(const j of Object.values(state.rdbJobs)){
            const g=groups.find(x=>j.source==='remote:'+x.primary);
            jobs.unshift({job:j.id,group:g?.id||0,status:j.status,source:j.source,origin:g?'primary':'manual',snapshot_at:now-90,created_at:now-10,analyzed_at:now-9,keys:j.objects_read,size:j.total_size,persistent:811,index_status:j.options.compare?'ready':''});
        }
        return {groups,jobs,remote:true,retained:16,index_budget:2147483648,index_used:8388608};
    }

    function startRDB(state, source, options, fileSize) {
        var active = Object.keys(state.rdbJobs).some(function (id) {
            var status = state.rdbJobs[id].status;
            return status === 'queued' || status === 'running';
        });
        if (active) {
            fail(800, 'too many running RDB analysis jobs');
        }
        var id = 'rdb-' + (state.productIndex + 1) + '-' + String(++state.rdbSequence).padStart(3, '0');
        state.rdbJobs[id] = {
            id: id,
            created_at: timestamp(),
            updated_at: timestamp(),
            status: 'queued',
            source: source,
            options: rdbOptions(options),
            file_size: fileSize || 268435456,
            bytes_read: 0,
            objects_read: 0,
            db_count: 0,
            total_size: 0,
            error: '',
            _polls: 0,
            _result: null
        };
        return {id: id};
    }

    function makeRDBResult(job) {
        var total = job.total_size;
        var typeSummary = [
            {name: 'string', size: Math.round(total * 0.42), size_readable: readable(total * 0.42), key_count: 734208},
            {name: 'hash', size: Math.round(total * 0.25), size_readable: readable(total * 0.25), key_count: 216084},
            {name: 'list', size: Math.round(total * 0.13), size_readable: readable(total * 0.13), key_count: 98420},
            {name: 'zset', size: Math.round(total * 0.12), size_readable: readable(total * 0.12), key_count: 142608},
            {name: 'set', size: Math.round(total * 0.08), size_readable: readable(total * 0.08), key_count: 93000}
        ];
        var dbSummary = [
            {name: 'db0', db: 0, size: Math.round(total * 0.68), size_readable: readable(total * 0.68), key_count: 873456},
            {name: 'db1', db: 1, size: Math.round(total * 0.22), size_readable: readable(total * 0.22), key_count: 282640},
            {name: 'db2', db: 2, size: Math.round(total * 0.10), size_readable: readable(total * 0.10), key_count: 128224}
        ];
        var prefixSummary = [
            {name: 'order', size: Math.round(total * 0.38), size_readable: readable(total * 0.38), key_count: 402180},
            {name: 'user', size: Math.round(total * 0.27), size_readable: readable(total * 0.27), key_count: 318420},
            {name: 'session', size: Math.round(total * 0.20), size_readable: readable(total * 0.20), key_count: 391800},
            {name: 'cache', size: Math.round(total * 0.15), size_readable: readable(total * 0.15), key_count: 171920}
        ];
        var bigKeys = [
            {db: 0, key: 'order:20261112:items', type: 'list', size: 18874368, size_readable: readable(18874368), element_count: 148203, encoding: 'listpack'},
            {db: 0, key: 'user:10086:profile', type: 'hash', size: 12582912, size_readable: readable(12582912), element_count: 48210, encoding: 'hashtable'},
            {db: 1, key: 'cache:hot:ranking', type: 'zset', size: 8388608, size_readable: readable(8388608), element_count: 68210, encoding: 'skiplist'},
            {db: 2, key: 'session:batch:7642', type: 'set', size: 5242880, size_readable: readable(5242880), element_count: 38420, encoding: 'hashtable'}
        ];
        var hotKeys = [
            {db: 0, key: 'order:864210:state', type: 'string', size: 2048, size_readable: readable(2048), element_count: 1, encoding: 'raw', frequency: 248},
            {db: 0, key: 'user:10086:session', type: 'string', size: 4096, size_readable: readable(4096), element_count: 1, encoding: 'raw', frequency: 192},
            {db: 1, key: 'cache:hot:ranking', type: 'zset', size: 8388608, size_readable: readable(8388608), element_count: 68210, encoding: 'skiplist', frequency: 127},
            {db: 2, key: 'session:current', type: 'hash', size: 65536, size_readable: readable(65536), element_count: 86, encoding: 'listpack', frequency: 93}
        ];
        var flamegraph = {
            name: 'root', value: total, children: dbSummary.map(function (db, dbIndex) {
                return {
                    name: db.name,
                    value: db.size,
                    children: prefixSummary.map(function (prefix, prefixIndex) {
                        return {
                            name: prefix.name,
                            value: Math.round(db.size * [0.42, 0.28, 0.18, 0.12][prefixIndex]),
                            children: [{
                                name: typeSummary[(dbIndex + prefixIndex) % typeSummary.length].name,
                                value: Math.round(db.size * [0.42, 0.28, 0.18, 0.12][prefixIndex] * 0.7)
                            }]
                        };
                    })
                };
            })
        };
        return {
            type_summary: typeSummary,
            db_summary: dbSummary,
            prefix_summary: prefixSummary,
            top_big_keys: bigKeys,
            top_hot_keys: hotKeys,
            flamegraph: flamegraph
        };
    }

    function advanceRDB(job) {
        if (job.status === 'done' || job.status === 'error' || job.status === 'canceled') {
            return;
        }
        job._polls++;
        job.status = 'running';
        var progress = Math.min(1, job._polls / 5);
        job.bytes_read = Math.min(job.file_size, Math.floor(job.file_size * progress));
        job.objects_read = Math.floor(1284320 * progress);
        job.db_count = progress < 0.2 ? 0 : (progress < 0.6 ? 2 : 3);
        job.total_size = Math.floor(187654320 * progress);
        job.updated_at = timestamp();
        if (progress === 1) {
            job.status = 'done';
            job._result = makeRDBResult(job);
        }
    }

    function requireRDB(state, id) {
        if (!state.rdbJobs[id]) {
            fail(800, 'RDB analysis job ' + id + ' not found');
        }
        return state.rdbJobs[id];
    }

    function publicRDBJob(job) {
        var result = job._result || {
            type_summary: [], db_summary: [], prefix_summary: [],
            top_big_keys: [], top_hot_keys: [], flamegraph: null
        };
        var progress = job.file_size ? Math.min(100, Math.floor(job.bytes_read * 100 / job.file_size)) : 0;
        return {
            id: job.id,
            created_at: job.created_at,
            updated_at: job.updated_at,
            status: job.status,
            source: job.source,
            options: job.options,
            file_size: job.file_size,
            bytes_read: job.bytes_read,
            objects_read: job.objects_read,
            db_count: job.db_count,
            total_size: job.total_size,
            progress: progress,
            error: job.error || '',
            summary: {
                source: job.source,
                status: job.status,
                progress: progress,
                file_size: job.file_size,
                file_size_readable: readable(job.file_size),
                bytes_read: job.bytes_read,
                bytes_read_readable: readable(job.bytes_read),
                key_count: job.objects_read,
                objects_read: job.objects_read,
                db_count: job.db_count,
                total_size: job.total_size,
                total_size_readable: readable(job.total_size),
                size_readable: readable(job.total_size)
            },
            type_summary: result.type_summary,
            db_summary: result.db_summary,
            prefix_summary: result.prefix_summary,
            top_big_keys: result.top_big_keys,
            top_hot_keys: result.top_hot_keys,
            type_stats: result.type_summary,
            db_stats: result.db_summary,
            prefix_stats: result.prefix_summary,
            big_keys: result.top_big_keys,
            hot_keys: result.top_hot_keys,
            flamegraph: result.flamegraph
        };
    }

    function cancelRDB(state, id) {
        var job = requireRDB(state, id);
        if (job.status !== 'done' && job.status !== 'error' && job.status !== 'canceled') {
            job.status = 'canceled';
            job.updated_at = timestamp();
        }
        return {};
    }

    function removeRDB(state, id) {
        requireRDB(state, id);
        delete state.rdbJobs[id];
        return {};
    }

    function dispatch(method, product, path, data, query) {
        if (method === 'GET' && path === '/console/tls') {
            return {listener:{mutual:false,expires_at_ms:Date.now()+90*86400000,sha256:'ac52'.repeat(16)},dashboard_https:true};
        }
        if (method === 'GET' && path === '/list') {
            return products.slice();
        }
        var state = cluster(product);
        var routes = [
            ['GET', '/topom', function () { return overview(state); }],
            ['GET','/api/topom/diagnostics/report/{xauth}',()=>fixtureReport(state,{
                product:state.product,at:Math.floor(Date.now()/1000),topology:'d234acb789a6',level:'warning',omitted:0,
                totals:{critical:0,warning:1,unknown:1,notice:0},
                monitor:{history:true,period_seconds:15,features:{backup:true,pitr:true},metrics:{qps:3250,monitor_coverage:1},
                    alerts:{status:'ready',enabled_rules:1,with_channels:0,firing:1,missing:0,dropped:0,evaluated_at:Math.floor(Date.now()/1000)-5},
                    signals:{metrics:{attempts:120,failures:1,queued:0,dropped:0,last_success:Math.floor(Date.now()/1000)-5}}},
                coverage:{proxies:2,proxy_samples:1,servers:4,server_samples:4,groups:2,primary_samples:2,latency:1,assigned:1024,pending:0,fresh_seconds:10,snapshot_state:'ready'},
                findings:[
                    {level:'warning',area:'容量',code:'memory_pressure',resource:'Group 2 · 10.0.0.1:6379',evidence:'主库内存 88.5%',advice:'核对增长趋势与淘汰量，评估扩容空间。'},
                    {level:'unknown',area:'采集',code:'missing_sample',resource:'Proxy 10.0.0.2:19000',evidence:'样本距今 27 秒，样本最长有效时间 10 秒',advice:'检查 Core 周期采集与主机时钟。'}
                ]
            })],
            ['GET','/api/topom/leadership/overview/{xauth}',()=>({
                cluster_name:product,cluster_id:'33fa4332-1b9b-4ef9-b2f6-da48227efd23',generation:1,node_id:'core-a',
                sample_time:timestamp(),directory_revision:12,confirmed:true,leader_ready:scenario!=='partial',
                leader:{node_id:'core-a',epoch:42,phase:scenario==='partial'?'degraded':'ready'},
                candidates:{'core-a':'10.20.0.1:18080','core-b':'10.20.0.2:18080','core-c':'10.20.0.3:18080'},
                candidate_ready:{'core-a':true,'core-b':true,'core-c':false},maintenance_node:'core-c',
                features:[
                    ['online_slot_moves','true',scenario==='partial'?'blocked':'required',scenario==='partial'?'请核对受限资源和每个入口的路由。':'操作前须重新核对身份、版本和资源。'],
                    ['rebalance_masters','false','disabled','未启用。'],
                    ['shared_tasks','true','required','操作前须重新核对身份、版本和资源。'],
                    ['failover_mode','observe','observe','仅观察，不自动提升副本。']
                ].map(([name,intent,check,message])=>({name,intent,check,message,supported:true,stage:'experimental'})),
                conditions:[
                    ['master','true','etcd','已核对当前 Master 身份。'],
                    ['takeover',scenario==='partial'?'false':'true','controller',scenario==='partial'?'请先核对受限资源。':'已完成本轮接管核对。'],
                    ['empty_groups',scenario==='partial'?'unknown':'true','controller',scenario==='partial'?'请单独核对目标分组。':'提交时仍需核对目标分组。'],
                    ['proxy_routes',scenario==='partial'?'unknown':'true','proxy_receipt',scenario==='partial'?'请检查进程身份和路由回执。':'本轮所有应在线入口均已确认路由。'],
                    ['candidate','true','node_probe','节点已就绪。','core-a'],['candidate','true','node_probe','节点已就绪。','core-b'],
                    ['candidate','false','node_probe','节点明确未就绪。','core-c']
                ].map(([type,status,source,message,object])=>({type,status,source,message,object,cluster_id:'33fa4332-1b9b-4ef9-b2f6-da48227efd23',
                    generation:1,epoch:42,required:2,confirmed:scenario==='partial'?1:2,sampled_ms:Date.now(),changed_ms:Date.now()-60000})),
                history:{previous:[{node_id:'core-b',epoch:37,reason:'step_down'},{node_id:'core-c',epoch:30,reason:'maintenance'}]},
                recovery_ms:340,lease_age_ms:300,renew_deadline_ms:10000,ownership_age_ms:280,progress_age_ms:100,
                metadata_writes:true,write_ready:scenario!=='partial',failover_mode:'observe',shared_tasks:false,
                blocked:scenario==='partial'?'restricted_resources':'',
                blocked_scopes:scenario==='partial'?{groups:{1:'migration_review_required',2:'migration_review_required'},slots:[11],proxies:['demo-a']}:null
            })],
            ['GET', '/api/topom/stats/{xauth}', function () { return buildStats(state); }],
            ['GET', '/api/topom/slots/{xauth}', function () { return state.slots; }],
            ['GET', '/api/topom/auth-guard/{xauth}', () => mockAuthGuard(state,query)],
            ['PUT', '/api/topom/auth-guard/{xauth}', (p,body) => mockAuthGuard(state,query,body)],
            ['GET', '/api/topom/audit/{xauth}', () => mockAudit(state,query)],
            ['PUT', '/api/topom/audit/{xauth}', (p,body) => mockAudit(state,query,body)],
            ['GET', '/api/topom/alerts/{xauth}', () => mockAlerts(state)],
            ['PUT', '/api/topom/alerts/{xauth}', (p, body) => mockAlerts(state,body)],
            ['GET','/api/topom/monitor/migration-pace/{xauth}',()=>mockPace(state)],
            ['PUT','/api/topom/slots/migration-pace/{xauth}',(p,body)=>mockPace(state,body)],
            ['PUT','/api/topom/slots/inspect/{xauth}',(_,q)=>{
                const groups=state.groups.filter(g=>!q.group||g.id===q.group);
                if(!groups.length) fail(800,'没有匹配的 Group');
                return {db:q.db,at:Math.floor(Date.now()/1000),topology:'mock-slots',paused:state.slotAction.disabled,
                    nodes:groups.map(g=>{
                        const show=g.id===1&&!state.asyncReleased;
                        const misplaced=g.id===1&&q.db===0?4:0;
                        return {group:g.id,address:g.servers[0]?.server,run_id:'mock-'+g.id,status:'ok',index:q.check_index?'ok':'not_checked',
                            keys:1250,skipped:0,misplaced,rows:misplaced?[{slot:579,owner:2,keys:misplaced}]:[],async_status:show?'cached':'idle',
                            async:show?{target:'10.20.2.20:6379',sending:0,blocked:0,timeout_ms:5000,idle_ms:43,last_use_ms:Date.now()}:null};
                    })};
            }],
            ['PUT','/api/topom/slots/async/{xauth}',(_,q)=>{
                if(!q.confirm||q.topology!=='mock-slots'||q.group!==1||state.asyncReleased) fail(800,'请重新巡检');
                if(q.action==='fence') return {result:'fenced'};
                if(!state.slotAction.disabled||q.action!=='cancel') fail(800,'请先停用 Action');
                state.asyncReleased=true;
                return {result:'cancelled'};
            }],
            ['GET','/api/topom/monitor/balance-effect/{xauth}',()=>state.effect||{status:'missing'}],
            ['GET', '/api/topom/monitor/balance/{xauth}', () => mockBalance(query,state)],
            ['PUT', '/api/topom/slots/smart-balance/{xauth}', (p,body)=>{
                if(!body.ticket||body.ticket!==state.balance?.ticket)fail(409,'invalid ticket');
                const v=state.balance;state.balance=null;
                state.effect={status:'ready',completed:1,total:1,traffic:false,groups:v.plan.groups.map(g=>({id:g.id,before:g.before,expected:g.after,current:g.after,memory_ready:true}))};
                return v;
            }],
            ['GET', '/api/topom/monitor/capacity/{xauth}', () => mockCapacity(query)],
            ['GET', '/api/topom/monitor/history/{xauth}', () => mockHistory(query)],
            ['GET', '/api/topom/monitor/snapshot/{xauth}', () => ({
                at:+query.get('at'), values:{'cluster/total':{qps:200}}, diagnostics:[{address:'10.0.0.1:19000',
                    keys:[{id:'08db27b3fc0a',db:0,slot:223,owner:{command:'GET'},reads:160,writes:2}], slow:[]}]
            })],
            ['GET', '/api/topom/xping/{xauth}', function () { return 'PONG'; }],
            ['PUT', '/api/topom/reload/{xauth}', function () { return overview(state); }],

            ['PUT', '/api/topom/proxy/create/{xauth}/:address', function (p) { return createProxy(state, p.address); }],
            ['PUT', '/api/topom/proxy/remove/{xauth}/:token/:force', function (p) { flag(p.force); return removeProxy(state, p.token); }],
            ['PUT', '/api/topom/proxy/remove/{xauth}/:token', function (p) { return removeProxy(state, p.token); }],
            ['PUT', '/api/topom/proxy/reinit/{xauth}/:token', function (p) {
                requireProxy(state, p.token);
                delete state.proxyIssues[p.token];
                return {};
            }],
            ['PUT', '/api/topom/proxy/online/{xauth}/:address', function (p) {
                for (var i = 0; i < state.proxies.length; i++) {
                    if (state.proxies[i].proxy_addr === p.address) {
                        delete state.proxyIssues[state.proxies[i].token];
                        return {};
                    }
                }
                var created = createProxy(state, p.address);
                delete state.proxyIssues[created.token];
                return created;
            }],

            ['PUT', '/api/topom/group/create/{xauth}/:gid', function (p) { return createGroup(state, p.gid); }],
            ['PUT', '/api/topom/group/remove/{xauth}/:gid', function (p) { return removeGroup(state, p.gid); }],
            ['PUT', '/api/topom/group/resync/{xauth}/:gid', function (p) { return resyncGroup(state, requireGroup(state, p.gid)); }],
            ['PUT', '/api/topom/group/resync-all/{xauth}', function () {
                state.groups.forEach(function (group) { resyncGroup(state, group); });
                return {};
            }],
            ['PUT', '/api/topom/group/add/{xauth}/:gid/:address/:datacenter', function (p) { return addGroupServer(state, p.gid, p.address, p.datacenter); }],
            ['PUT', '/api/topom/group/add/{xauth}/:gid/:address', function (p) { return addGroupServer(state, p.gid, p.address, ''); }],
            ['PUT', '/api/topom/group/del/{xauth}/:gid/:address', function (p) { return deleteGroupServer(state, p.gid, p.address); }],
            ['GET', '/api/topom/group/capabilities/{xauth}', ()=>{
                const groups=state.groups.filter(g=>!Number(query.get('group')) || g.id===Number(query.get('group')));
                if(!groups.length) fail(800,'没有匹配的 Group');
                const nodes=groups.flatMap(g=>g.servers.map((server,i)=>({
                    address:server.server,group:g.id,index:i,version:g.id===2 && i?'9.2.1':'9.2.2',
                    databases:16,commands:g.id===2 && i?449:450,
                    status:i?(g.id===2?'incompatible':'different'):'ready',
                    missing:g.id===2 && i?['MSETEX']:[],setting_drift:i?['hz']:[]
                })));
                return {nodes,strict:false,expected:450,version:'9.2.2',databases:16,reference:nodes[0]?.address,
                    reference_status:nodes[0]?.status,topology:'mock-topology'};
            }],
            ['PUT', '/api/topom/group/failover/{xauth}', (_,q)=>{
                const g=requireGroup(state,q.group), sentinel=state.sentinels.length>0;
                const view={group:g.id,mode:sentinel?'sentinel':'direct',source:g.servers[0]?.server,
                    replicas:g.servers.length-1,slots:state.slots.filter(m=>m.group_id===g.id).length,proxies:state.proxies.length,offset:'540120'};
                const active=g.promoting?.planned;
                if(q.action==='check'){
                    if(active) return {...view,...active,status:'pending'};
                    if(!sentinel && !g.servers[q.index]) fail(800,'请选择当前组的副本');
                    state.plan={...view,target:sentinel?'':g.servers[q.index].server,ticket:'preview-'+Date.now(),status:'ready'};
                    return state.plan;
                }
                if(q.action==='start' && state.plan?.ticket===q.ticket && state.plan?.group===q.group && q.confirm==='FAILOVER'){
                    g.promoting={state:'prepared',index:-1,planned:{...view,target:state.plan.target,id:'plan-'+Date.now(),submitted:true}};
                    state.plan=null;
                    return {...g.promoting.planned,status:'accepted'};
                }
                if(active && q.id===active.id && (q.action==='keep'||q.action==='verify')){
                    const keep=q.action==='keep';
                    const destination=keep?active.source:active.target||g.servers[1].server;
                    promoteGroupServer(state,g.id,destination);
                    return {...view,target:destination,status:keep?'kept':'switched'};
                }
                fail(800,'切换预览或任务已变化，请刷新');
            }],
            ['PUT', '/api/topom/group/promote/{xauth}/:gid/:address', function (p) { return promoteGroupServer(state, p.gid, p.address); }],
            ['PUT', '/api/topom/group/replica-groups/{xauth}/:gid/:address/:value', function (p) { return setReplicaGroup(state, p.gid, p.address, p.value); }],
            ['PUT', '/api/topom/group/replica-groups-all/{xauth}/:value', function (p) {
                var enabled = flag(p.value);
                state.groups.forEach(function (group) {
                    group.servers.forEach(function (server) { server.replica_group = enabled; });
                });
                return {};
            }],
            ['PUT', '/api/topom/group/action/create/{xauth}/:address', function (p) { return setSyncAction(state, p.address, true); }],
            ['PUT', '/api/topom/group/action/remove/{xauth}/:address', function (p) { return setSyncAction(state, p.address, false); }],

            ['PUT', '/api/topom/sentinels/add/{xauth}/:address', function (p) { return addSentinel(state, p.address); }],
            ['PUT', '/api/topom/sentinels/del/{xauth}/:address/:force', function (p) { flag(p.force); return deleteSentinel(state, p.address); }],
            ['PUT', '/api/topom/sentinels/del/{xauth}/:address', function (p) { return deleteSentinel(state, p.address); }],
            ['PUT', '/api/topom/sentinels/resync-all/{xauth}', function () { state.sentinelOutOfSync = false; return {}; }],

            ['PUT', '/api/topom/slots/action/create-some/{xauth}/:from/:to/:count', function (p) { return createSlotsSome(state, p.from, p.to, p.count); }],
            ['PUT', '/api/topom/slots/action/create-range/{xauth}/:beg/:end/:gid', function (p) { return createSlotsRange(state, p.beg, p.end, p.gid); }],
            ['PUT', '/api/topom/slots/action/create/{xauth}/:sid/:gid', function (p) {
                var slot = requireSlot(state, p.sid);
                slot.action = {index: 0, state: 'pending', target_id: requireGroup(state, p.gid).id};
                return {};
            }],
            ['PUT', '/api/topom/slots/action/remove/{xauth}/:sid', function (p) { requireSlot(state, p.sid).action = {}; return {}; }],
            ['PUT', '/api/topom/slots/action/disabled/{xauth}/:value', function (p) { state.slotAction.disabled = flag(p.value); return {}; }],
            ['PUT', '/api/topom/slots/action/interval/{xauth}/:value', function (p) {
                state.slotAction.interval = Math.min(1000000, integer(p.value, 'slot action interval', 0));
                return {};
            }],
            ['PUT', '/api/topom/slots/rebalance/{xauth}/:confirm', function (p) {
                var confirmed = flag(p.confirm);
                var plan = rebalancePlan(state);
                if (confirmed && query.has('expected_plan') && query.get('expected_plan') !== slotPlanDigest(plan)) {
                    fail(800, 'rebalance plan changed: preview again');
                }
                return confirmed ? applyRebalance(state, plan) : plan;
            }],
            ['PUT', '/api/topom/slots/assign/{xauth}/offline', function (p, body) { return assignSlots(state, body, true); }],
            ['PUT', '/api/topom/slots/assign/{xauth}', function (p, body) { return assignSlots(state, body, false); }],

            ['GET','/api/topom/acl/inspect/{xauth}',()=>({revision:state.acl.revision,at:Math.floor(Date.now()/1000),baseline:true,distinct:state.aclFixed?1:2,topology:'mock',
                nodes:[0,1].map(index=>({group:1,index,address:'127.0.0.1:'+(6379+index),status:'ok',run_id:'s'+index,digest:(index&&!state.aclFixed?'2':'1').repeat(64),drift:!!index&&!state.aclFixed,missing:index&&!state.aclFixed?1:0}))})],
            ['GET','/api/topom/acl/log/{xauth}',()=>[{reason:'channel',context:'toplevel',at_ms:Date.now(),count:3}]],
            ['PUT','/api/topom/acl/repair/{xauth}',(p,b)=>{if(b.index!==1||b.confirm!=='REPAIR'||b.expected_revision!==state.acl.revision)fail(409,'stale');state.aclFixed=true;return {status:'verified'};}],
            ['GET', '/api/topom/acl/{xauth}', function () { return aclView(state); }],
            ['PUT', '/api/topom/acl/{xauth}', function (p, body) { return replaceACL(state, body); }],
            ['PUT', '/api/topom/acl/sync/{xauth}', function () { state.acl.sync_status = 'ready'; return aclView(state); }],
            ['GET','/api/topom/proxy/cache-entries/{xauth}',()=>{
                const p=mockCacheRules(state).proxies.find(p=>p.token===query.get('target'));
                if (!p) fail(800,'节点不存在');
                const rows=[{entry_id:'1',db:0,slot:42,hits:12,remaining_ms:230,fingerprint:'a53b'.repeat(8),value_bytes:150,resident_bytes:640}];
                return {revision:p.revision,captured_at_ms:Date.now(),usage:p.usage,entries:p.usage.entries?rows.filter(e=>
                    (!query.has('db') || +query.get('db')===e.db)&&(!query.has('slot') || +query.get('slot')===e.slot)) : []};
            }],
            ['GET', '/api/topom/proxy/cache-rules/{xauth}', function () { return mockCacheRules(state); }],
            ['PUT', '/api/topom/proxy/cache-rules/{xauth}', function (p, body) { return mockCacheRules(state, body); }],
            ['PUT', '/api/topom/diagnostics/sessions/close/{xauth}', function (_, body) {
                if (!body.confirm) fail(400, 'confirm');
                state.closedSessions = state.closedSessions || [];
                return body.targets.map(({token, id, boot}) => {
                    const key = token + '/' + id;
                    const stale = boot !== token || state.closedSessions.includes(key);
                    if (!stale) state.closedSessions.push(key);
                    return {token, id, status: stale ? 'stale' : 'requested'};
                });
            }],
            ['GET','/api/topom/diagnostics/valkey/{xauth}',()=>{
                const nodes=['primary','replica'].map((role,index)=>({group:1,index,role,address:'127.0.0.1:'+(6379+index)}));
                const selected=nodes[+query.get('index')||0],at=Math.floor(Date.now()/1000),command=query.get('command')||'get',event=query.get('event')||'command';
                return {nodes,selected,command,event,at,status:{node:'ok',histogram:'ok',doctor:selected.index?'denied':'ok',history:'ok',latest:'ok'},
                    doctor:selected.index?undefined:'spikes',tips:['fork'],latest:[{name:'fork',at,latest_ms:12,max_ms:20,total_ms:32,count:2}],
                    history:event==='fork'?[[at-10,20],[at,12]]:[],histograms:[{name:command,calls:120,buckets_us:[[1,20],[4,98],[16,120]]}],
                    metrics:{latest_fork_usec:12400,mem_fragmentation_ratio:1.08,used_memory_scripts:9437,io_threads_active:1,repl_compression_saved_percent:54,connected_priority_clients:3,rdb_save_failed:0,aof_write_failed:0}};
            }],
            ['GET', '/api/topom/diagnostics/server-logs/{xauth}', () => {
                const kind = query.get('kind');
                const at = Math.floor(Date.now()/1000);
                const source = kind === 'slow' ? 'SLOWLOG' : 'COMMANDLOG';
                const nodes = ['primary', 'replica'].map((role, i) => ({role, source, address: '10.20.0.1:' + (6379+i), group: 1,
                    status: i ? 'denied' : 'ok', scanned: i ? 0 : 1, matched: 0, invalid: 0})).filter(n =>
                    (!query.has('role') || n.role === query.get('role')) && (!query.has('group') || n.group === +query.get('group')));
                let rows = nodes.filter(n => n.status === 'ok').map(n => ({...n, at: at - 8, id: '33', command: 'MGET', argc: 3,
                    value: kind === 'slow' ? 50000 : 1048576})).filter(r => (!query.has('command') || query.get('command').toUpperCase() === r.command)
                        && r.at >= +query.get('since') && r.value >= +query.get('minimum'));
                if (rows.length) nodes[0].matched = rows.length;
                return {kind, at, nodes, rows, matched:rows.length, responded:nodes.filter(n => n.status==='ok').length};
            }],
            ['GET', '/api/topom/diagnostics/sessions/{xauth}', function () { return mockSessions(state, query); }],
            ['GET', '/api/topom/diagnostics/traffic/{xauth}', function () { return mockTraffic(state, query); }],
            ['PUT', '/api/topom/diagnostics/traffic/memory/{xauth}', (p, body) => {
                return state.memory = {...body, at_ms:Date.now(), bytes:2304, status:'ok'};
            }],
            ['PUT', '/api/topom/diagnostics/traffic/{xauth}', function (p, body) {
                state.memory = null;
                state.traffic = {...body, start: Date.now()};
                return mockTraffic(state, query);
            }],
            ['GET', '/api/topom/diagnostics/trace/{xauth}', () => mockTrace(state)],
            ['PUT', '/api/topom/diagnostics/trace/{xauth}', (p, body) => mockTrace(state,body)],
            ['GET', '/api/topom/diagnostics/latency/{xauth}', function () { return mockLatency(state); }],
            ['PUT', '/api/topom/diagnostics/latency/{xauth}', function (p, body) {
                state.latency = Object.assign({start: Math.floor(Date.now() / 1000)}, body);
                return mockLatency(state);
            }],
            ['POST', '/api/topom/access-preview/{xauth}', (p, body) => Object.fromEntries(state.proxies.map(x=>{
                const rule=body.rules.find(r=>r.action!=='group' && (!r.targets?.length || r.targets.includes(x.token)));
                const fallback=rule?.action==='whitelist' && !(rule.sources||[]).includes(body.ip);
                const deny=fallback || rule?.action==='deny';
                return [x.token,{allowed:rule?.mode!=='enforce' || !deny,rule:rule?.id,fallback,would_deny:rule?.mode==='observe' && deny}];
            }))],
            ['GET','/api/topom/tasks/{xauth}',()=>mockTasks(state)],
            ['GET','/api/topom/tasks/rollout/{xauth}',()=>({plan_digest:'b'.repeat(64),digest:'9'.repeat(64),
                min_online:1,available:state.proxies.length,drain_seconds:60,verify_seconds:60,soak_seconds:30,
                nodes:state.proxies.map((p,i)=>({token:p.token,address:p.proxy_addr,version:'demo',artifact:'e'.repeat(64),
                    clients:32+i,in_flight:i,status:'ready'}))})],
            ['PUT','/api/topom/tasks/{xauth}',(p,body)=>mockTasks(state,body)],
            ['GET','/api/topom/parameters/tls/{xauth}',()=>mockPeerTLS(state,query.get('proxy'))],
            ['PUT','/api/topom/parameters/tls/{xauth}',(p,q)=>mockPeerTLS(state,query.get('proxy'),q)],
            ['GET','/api/topom/parameters/functions/{xauth}',()=>mockFunctionLibraries(state)],
            ['PUT','/api/topom/parameters/functions/{xauth}',(p,q)=>mockFunctionLibraries(state,q)],
            ['GET','/api/topom/parameters/valkey/{xauth}',()=>mockValkeyParameters(state)],
            ['PUT','/api/topom/parameters/valkey/{xauth}',(p,body)=>mockValkeyParameters(state,body)],
            ['GET','/api/topom/parameters/{xauth}',()=>mockParameters(state)],
            ['PUT','/api/topom/parameters/{xauth}',(p,body)=>mockParameters(state,body)],
            ['GET', '/api/topom/policies/{xauth}/:kind', p => mockPolicy(state, p.kind)],
            ['PUT', '/api/topom/policies/{xauth}/:kind', (p, body) => mockPolicy(state, p.kind, body)],
            ['GET', '/api/topom/proxy/qps-limit/{xauth}', function () { return state.qps; }],
            ['PUT', '/api/topom/proxy/qps-limit/{xauth}', function (p, body) { return saveQPSLimit(state, body); }],

            ['GET', '/api/topom/pitr/jobs/{xauth}', function () {
                state.pitrJobs.forEach(advancePitr);
                return state.pitrJobs.map(publicPitrJob);
            }],
            ['PUT', '/api/topom/pitr/create/{xauth}', function (p, body) { return createPitr(state, body); }],
            ['PUT', '/api/topom/pitr/cancel/{xauth}/:id', function (p) { return cancelPitr(state, p.id); }],
            ['PUT', '/api/topom/pitr/remove/{xauth}/:id', function (p) { return removePitr(state, p.id); }],
            ['GET', '/api/topom/pitr/{xauth}/:id', function (p) {
                var job = requirePitr(state, p.id);
                advancePitr(job);
                return publicPitrJob(job);
            }],

            ['POST', '/api/topom/data-migration/preflight/{xauth}', (p,b)=>({state:'passed',source:{nodes:1,required:['PING','INFO',b.mode==='scan'?'SCAN':'PSYNC']},
                target:{nodes:3,valkey:true,required:['PING','INFO','RESTORE']},warnings:b.empty_db_before_sync?['flush']:[]})],
            ['GET', '/api/topom/data-migration/commands/{xauth}', ()=>[{name:'SET',category:'STRING',has_keys:true},{name:'RESTORE',category:'GENERIC',has_keys:true}]],
            ['GET','/api/topom/data-migration/report/{xauth}/:id',p=>{
                const j=requireMigration(state,p.id);
                return {id:p.id,mode:j.mode,state:j.state,as_of:timestamp(),elapsed_seconds:30,stats:j.stats,
                    check_state:j._check?.state||'none',equal:j._check?.equal||0,different:j._check?.different||0,
                    recovery:j.source_reconnect_attempts?'live_only':'disabled',reconnect_limit_per_shard:j.source_reconnect_attempts||0,
                    checks:{finished:j.state==='succeeded',drained:!!j.stats.consistent,topology:true,verification:false},
                    checkpoints:j.mode==='sync'?[{shard:1,received:'9007199254740993',parsed:'9007199254740993',applied:'9007199254740993',confirmed:false}]:[],
                    manual:['freeze','backup','scope','sample','rollback']};
            }],
            ['GET','/api/topom/data-migration/check/{xauth}/:id',p=>requireMigration(state,p.id)._check||{state:'none'}],
            ['PUT','/api/topom/data-migration/check/{xauth}/:id',(p,b)=>{
                const j=requireMigration(state,p.id);
                j._check=mockDifference(b.keys_per_second,b.ttl_tolerance_ms);
                return j._check;
            }],
            ['GET', '/api/topom/data-migration/jobs/{xauth}', function () {
                state.migrationJobs.forEach(advanceMigration);
                return state.migrationJobs.map(function (job) { return publicMigrationJob(job, false); });
            }],
            ['PUT', '/api/topom/data-migration/create/{xauth}', function (p, body) { return createMigration(state, body); }],
            ['GET', '/api/topom/data-migration/get/{xauth}/:id', function (p) {
                return publicMigrationJob(requireMigration(state, p.id), true);
            }],
            ['PUT', '/api/topom/data-migration/stop/{xauth}/:id', function (p) { return stopMigration(state, p.id); }],
            ['PUT', '/api/topom/data-migration/remove/{xauth}/:id', function (p) { return removeMigration(state, p.id); }],
            ['GET', '/api/topom/data-migration/log/{xauth}/:id', function (p, body, query) {
                return migrationLog(state, p.id, query);
            }],
            ['GET', '/api/topom/data-migration/topology/codis/{xauth}', function () { return migrationTopology(state); }],

            ['GET', '/api/topom/rdb-analysis/backups/{xauth}', ()=>mockBackup(state)],
            ['GET', '/api/topom/rdb-analysis/backups/{xauth}/:id', p=>mockBackup(state).sets.find(s=>s.id===p.id)],
            ['PUT', '/api/topom/rdb-analysis/backups/{xauth}', (p,b)=>{
                if(b.action==='collect')return mockBackup(state,true).sets[0];
                if(b.action==='preflight')return state.restore={id:'mock-check',set_id:b.id,state:'done',operation:b.action,topology_digest:b.topology_digest,checked:3,groups:3,completed:0,keys:60,restored:0,verified:0,expired:0,libraries:1,oldest_snapshot:Math.floor(Date.now()/1000)-240,skew_seconds:120};
                if(b.action==='restore'){
                    if(b.id!==state.restore?.id||state.restore.operation!=='preflight'||b.confirm!=='restore-demo')fail(400,'restore preflight required');
                    state.drills=state.drills||[];
                    state.drills.unshift({id:'drill-'+Date.now(),set_id:state.restore.set_id,state:'done',finished_at:Math.floor(Date.now()/1000),
                        duration_seconds:17,groups:3,completed:3,verified:59,expired:1});
                    state.drills=state.drills.slice(0,20);
                    return state.restore={...state.restore,id:'mock-complete',operation:b.action,completed:3,restored:59,expired:1,verified:59};
                }
                if(['bgsave','rewrite','snapshot','coordinated'].includes(b.action)){
                    if(b.confirm!==(b.action==='coordinated'?'PAUSE-WRITES':b.action.toUpperCase())||b.topology_digest!=='mock')fail(400,'invalid confirmation');
                    const s=mockBackup(state,true).sets[0];
                    s.operation=b.action;s.coordinated=b.action==='coordinated';s.fresh=b.action==='snapshot'||s.coordinated;s.only_group=b.group;
                    if(s.coordinated){s.snapshot_window={pause_ms:3000,elapsed_ms:23};s.issues=[];s.skew_seconds=0;}
                    if(b.group)Object.assign(s,{bytes:0,collected:0,s3:false,location:'',manifest:false,uploaded:0,issues:['maintenance_only']});
                    for(const f of s.files)if(!b.group||b.group===f.group)f.persistence={status:'ok',accepted:true,before:2,after:3,last_save:s.created_at,pause_remaining_ms:s.coordinated?2980:0};
                    return s;
                }
                const s=mockBackup(state).sets.find(x=>x.id===b.id);
                if(!s||b.revision!==s.revision)fail(800,'backup set changed');
                s.operation=b.action;s.revision++;
                if(b.action==='verify')s.verified_at=Math.floor(Date.now()/1000);
                if(b.action==='upload'){
                    s.manifest=true;s.uploaded=s.groups;s.issues=['skew'];s.state='done';s.error='';
                    for(const f of s.files){f.uploaded=true;f.upload_error='';}
                }
                return s;
            }],
            ['GET', '/api/topom/rdb-analysis/catalog/{xauth}', ()=>rdbCatalog(state)],
            ['POST', '/api/topom/rdb-analysis/compare/{xauth}', (p,body)=>{
                const cat=rdbCatalog(state),points=[];
                for(const rows of body.series){
                    const groups=rows.map(s=>cat.jobs.find(j=>j.job===s.job));
                    const size=groups.reduce((a,b)=>a+b.size,0),times=groups.map(j=>j.snapshot_at);
                    points.push({groups,first:Math.min(...times),last:Math.max(...times),keys:groups.length*1000,size,change:size-(points.at(-1)?.size||size)});
                }
                const response={points,ordered:points.every((p,i)=>!i||p.first>points[i-1].last),key_change:0,change:points.at(-1).size-points[0].size};
                if([...points[0].groups,...points.at(-1).groups].some(j=>!j.index_status)) return {...response,reason:'index_required'};
                const before={group:1,size:128,type:'hash'},after={...before,size:1024};
                const empty={count:0,top:[]};
                return {...response,diff:{shared:911,ambiguous:2,moved:empty,retyped:empty,shrink:empty,
                    growth:{count:1,top:[{db:0,key:'account:profile',before,after,delta:896}]},
                    added:{count:1,top:[{db:0,key:'account:recent',after,delta:1024}]},
                    removed:{count:1,top:[{db:0,key:'account:past',before,delta:-128}]}}};
            }],
            ['POST', '/api/topom/rdb-analysis/aggregate/{xauth}', (p,body)=>{
                const cat=rdbCatalog(state);
                const groups=body.jobs.map(o=>({...cat.jobs.find(j=>j.job===o.job),group:o.group}));
                const missing=cat.groups.map(g=>g.id).filter(id=>!groups.some(g=>g.group===id));
                const sum=field=>groups.reduce((n,g)=>n+g[field],0);
                const times=groups.map(g=>g.snapshot_at);
                const k=groups[0];
                return {groups,missing,all_primaries:!missing.length&&groups.every(g=>g.origin==='primary'),size:sum('size'),keys:sum('keys'),options:{top_n:20},
                    skew_seconds:Math.max(...times)-Math.min(...times),big_keys:[{group:k.group,db:0,key:'order:items',size:8192,type:'hash'}],
                    longest:[{group:k.group,db:0,key:'user:summary',length:192,type:'string'}],prefixes:[{name:'db0:order:*',size:8192,key_count:12}],
                    types:[{name:'hash',size:8192,key_count:12}],ttl:[{name:'persistent',key_count:sum('persistent'),size:8192}]};
            }],
            ['PUT', '/api/topom/rdb-analysis/start/{xauth}', function (p, body) {
                if (!body || !body.path) { fail(800, 'missing RDB analysis path'); }
                return startRDB(state, 'workspace:' + body.path, body.options, 268435456);
            }],
            ['POST', '/api/topom/rdb-analysis/upload/{xauth}', function () {
                return startRDB(state, 'upload:browser-upload.rdb', null, 268435456);
            }],
            ['PUT', '/api/topom/rdb-analysis/remote-fetch/{xauth}', function (p, body) {
                if (!body || !findServer(state, body.server_addr)) { fail(800, 'server_addr is not in the current product'); }
                return startRDB(state, 'remote:' + body.server_addr, body.options, 314572800);
            }],
            ['PUT', '/api/topom/rdb-analysis/cancel/{xauth}/:id', function (p) { return cancelRDB(state, p.id); }],
            ['PUT', '/api/topom/rdb-analysis/remove/{xauth}/:id', function (p) { return removeRDB(state, p.id); }],
            ['GET', '/api/topom/rdb-analysis/{xauth}/:id', function (p) {
                var job = requireRDB(state, p.id);
                advanceRDB(job);
                return publicRDBJob(job);
            }]
        ];

        for (var i = 0; i < routes.length; i++) {
            if (routes[i][0] !== method) {
                continue;
            }
            var values = match(path, routes[i][1]);
            if (values) {
                return routes[i][2](values, data, query);
            }
        }
        fail(404, 'unsupported Mock API route: ' + method + ' ' + path);
    }

    function assignSlots(state, mappings, offline) {
        if (!Array.isArray(mappings)) {
            fail(800, 'slot assignment requires an array');
        }
        mappings.forEach(function (mapping) {
            var slot = requireSlot(state, mapping.id);
            slot.group_id = offline ? 0 : requireGroup(state, mapping.group_id).id;
            slot.action = {};
        });
        return {};
    }

    function guard(method, path) {
        if (scenario === 'error') {
            fail(500, 'mock core request failed (scenario=error)');
        }
        if (scenario === 'forbidden') {
            fail(403, 'current account is forbidden by scenario=forbidden');
        }
        var preview = /\/slots\/rebalance\/\{xauth\}\/0$/.test(path);
        if (scenario === 'submit-error' && method !== 'GET' && !preview) {
            fail(500, 'mock submit failed; no state was changed (scenario=submit-error)');
        }
    }

    this.list = function () {
        return delayed(function () {
            guard('GET', '/list');
            return products.slice();
        }, 500);
    };

    this.request = function (method, product, path, data, config) {
        var normalizedMethod = String(method || 'GET').toUpperCase();
        var normalizedPath = canonicalPath(path);
        var query = new URLSearchParams(String(path || '').split('#')[0].split('?')[1] || '');
        var delay = normalizedMethod === 'GET' ? (normalizedPath === '/topom' || normalizedPath === '/list' ? 500 : 250) : 900;
        return delayed(function () {
            guard(normalizedMethod, normalizedPath);
            return dispatch(normalizedMethod, product, normalizedPath, data, query);
        }, delay);
    };
}]);

// 只随 mock-api.js 加载，演练入口重开内存数据，永远保留 mock=1。
consoleApp.component('mockWalkthrough', {
    bindings: {open: '<', route: '<', onClose: '&'},
    template: `
        <aside ng-if="$ctrl.current && !$ctrl.dismissed" class="walkthrough-hint" aria-label="本次演练">
            <div><strong>演练 · {{$ctrl.current.title}}</strong>
                <p>{{$ctrl.current.action}}</p>
                <p class="form-hint">核对结果 · {{$ctrl.current.evidence}}</p></div>
            <div class="card-actions">
                <a class="text-button" ng-href="{{$ctrl.start()}}">回到演练入口</a>
                <button type="button" class="text-button" ng-click="$ctrl.dismissed=true">收起说明</button>
            </div>
        </aside>
        <resource-drawer open="$ctrl.open" title="'选择演练场景'" subtitle="'Mock · 仅浏览器内数据'"
            show-submit="false" width="680" on-close="$ctrl.onClose()">
            <p class="form-hint">选择后重新载入当前集群的示例。页面内未保存的操作会清空，不会接入真实集群。</p>
            <nav class="walkthrough-options" aria-label="演练场景">
                <button type="button" ng-repeat="item in $ctrl.scenes track by item.name" ng-click="$ctrl.use(item)"
                    ng-attr-aria-current="{{item.name===$ctrl.current.name?'true':undefined}}">
                    <b>{{item.title}}</b><span>{{item.action}}</span>
                </button>
                <button type="button" ng-click="$ctrl.use()"><b>恢复综合示例</b><span>回到包含多种状态的默认数据。</span></button>
            </nav>
        </resource-drawer>`,
    controller: ['$window', function (win) {
        this.scenes = [
            ['healthy','健康基线','overview/monitor','先检查监控链路，再查看实时概览。','4 个入口和 6 个存储节点有有效样本，1024 个 slot 均已分配。'],
            ['hotspot','单个 slot 热点','diagnostics/traffic','打开 slot 视图和热键列表，比较第 34 个 slot 与相邻 slot。','读流量集中在同一 slot。查看键指纹，避免立即迁移整个组。'],
            ['lag','副本积压','diagnostics/report','从健康报告定位 Group 2，再核对上游连接。','复制链路仍连通，但副本落后 64 MiB。不要仅凭在线状态提升。'],
            ['failover','主库视图冲突','groups','比对 Group 1 的拓扑中的主库和 Sentinel 观察到的主库。','候选地址与原主库不同，保留现场并暂停再次切换。'],
            ['proxy-down','入口失联','proxies','按状态找到失联的第一个 Proxy，核对剩余入口。','只有一台管理端不可达，业务端是否中断仍需独立探测。'],
            ['rebalance','slot 迁移积压','slots','比较执行中和等待中的 slot，检查迁移方向。','有 8 个迁移中和 12 个等待中的 slot。先确认当前批次。'],
            ['backup-stale','备份过期','analysis/backup','打开灾备就绪度，查看完整候选集与最早快照。','文件齐全，最早快照超过时效阈值。应补充新快照并回读。'],
            ['migration-diff','迁移差异','migration','查看「用户集群 SCAN 迁出」的详情，展开校验与切换报告。','作业结束，校验仍有缺键和过期时间差异。暂停切流。'],
            ['partial','采样缺口','overview/monitor','查看监控链路和诊断报告，核对登记数和有效样本。','缺少入口和节点样本，缺测不能当作零负载。']
        ].map(([name,title,path,action,evidence])=>({name,title,path,action,evidence}));
        const name=new URLSearchParams(win.location.search).get('scenario');
        this.current=this.scenes.find(item=>item.name===name);
        const href=item=>'#/'+encodeURIComponent(this.route?.product||'kibikv-demo')+'/'+(item?.path||'overview');
        this.start=()=>href(this.current);
        this.use=item=>{
            const next=new URL(win.location.href);
            next.search='?mock=1';
            if (item) next.searchParams.set('scenario', item.name);
            next.hash=href(item);
            if (next.search===win.location.search) {
                win.location.replace(next.href);
                win.location.reload();
            } else win.location.assign(next.href);
        };
    }]
});

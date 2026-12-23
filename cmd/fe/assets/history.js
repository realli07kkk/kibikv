'use strict';

dashboard.component('historyPanel', {
    bindings: {product: '<'},
    template: `
        <div class="diag-stack history-panel" aria-label="历史监控">
            <section class="card">
                <header class="card-header">
                    <div><h2 class="card-title">历史监控</h2>
                        <p ng-if="$ctrl.view.frames">本地保留 {{$ctrl.date($ctrl.view.oldest)}} 至 {{$ctrl.date($ctrl.view.latest)}} · {{$ctrl.view.frames | number}} 份快照 · {{$ctrl.size($ctrl.view.bytes)}} / {{$ctrl.size($ctrl.view.budget)}}</p>
                    </div>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.export()" ng-disabled="$ctrl.busy || !$ctrl.view.rows.length">导出 CSV</button>
                </header>
                <p ng-if="$ctrl.view.status==='disabled'" class="inline-alert inline-alert--info">历史监控尚未启用。在 Dashboard 设置 history_enabled 和历史目录后重新启动。实时概览仍可使用。</p>
                <p ng-if="$ctrl.view.status==='starting'" class="form-hint">等待首轮采集。</p>
                <p ng-if="$ctrl.view.status==='storage_error'" role="alert" class="inline-alert inline-alert--error">存储不可用，请检查 Dashboard 的目录与磁盘。可查询的历史可能不完整。</p>
                <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
                <form name="query" ng-submit="query.$valid && $ctrl.load()">
                    <div class="diag-controls">
                        <label class="form-label">资源类型<select class="form-control" ng-model="$ctrl.scope" ng-disabled="$ctrl.busy"
                            ng-change="$ctrl.changeScope()" ng-options="s.id as s.name for s in $ctrl.scopes"></select></label>
                        <label class="form-label">监控指标<select class="form-control" ng-model="$ctrl.metric"
                            ng-options="m as $ctrl.label(m) for m in $ctrl.metrics"></select></label>
                        <label class="form-label">查询范围<select class="form-control" ng-model="$ctrl.range">
                            <option value="5m">5 分钟</option><option value="1h">1 小时</option><option value="6h">6 小时</option>
                            <option value="1d">1 天</option><option value="7d">7 天</option><option value="30d">30 天</option><option value="custom">自定义</option>
                        </select></label>
                        <label class="form-label" ng-if="$ctrl.range==='custom'">开始时间<input class="form-control" type="datetime-local" required ng-model="$ctrl.start"></label>
                        <label class="form-label" ng-if="$ctrl.range==='custom'">结束时间<input class="form-control" type="datetime-local" required ng-model="$ctrl.end"></label>
                        <label class="form-label">同期比较<select class="form-control" ng-model="$ctrl.compare">
                            <option value="none">不对比</option><option value="previous">前一时段</option><option value="day">前一天</option><option value="week">前一周</option>
                        </select></label>
                        <label class="form-label">峰值 Top N<input class="form-control" type="number" min="1" max="20" required ng-model="$ctrl.top"></label>
                        <button class="button button-primary" ng-disabled="$ctrl.busy || query.$invalid">查询趋势</button>
                    </div>
                    <details ng-if="$ctrl.view.names.length>1" class="diag-details">
                        <summary>指定资源 · 已选择 {{$ctrl.selectedCount()}} 项，留空按峰值排名</summary>
                        <div class="history-targets">
                            <label ng-repeat="t in $ctrl.view.names"><input type="checkbox" ng-model="$ctrl.target[t]"> {{t}}</label>
                        </div>
                    </details>
                </form>
            </section>
            <section class="card" ng-if="$ctrl.view.enabled">
                <header class="card-header"><div>
                    <h2 class="card-title">{{$ctrl.label($ctrl.view.metric)}} · {{$ctrl.scopeText}}</h2>
                    <p>按时间桶取最后一个有效采样时刻，缺测不补零。橙色竖线为故障和变更事件。同期数据平移至当前时间轴显示。</p>
                </div></header>
                <p class="form-hint" ng-if="$ctrl.view.offset && !$ctrl.hasComparison">所选对比时段没有可用样本。</p>
                <p ng-if="$ctrl.view.missing || $ctrl.view.dropped" class="inline-alert inline-alert--warning">读取异常 {{$ctrl.view.missing}} 份，丢弃 {{$ctrl.view.dropped}} 项。结果仅供参考。</p>
                <trend-chart series="$ctrl.lines" height="300" events="$ctrl.view.events"></trend-chart>
                <div class="diag-scroll" ng-if="$ctrl.view.rows.length"><table class="diag-table" aria-label="历史峰值排名">
                    <thead><tr><th>资源</th><th>峰值</th><th>末值</th><th>采样点</th><th>最后采样</th><th>诊断</th></tr></thead>
                    <tbody><tr ng-repeat="r in $ctrl.view.rows">
                        <td>{{r.name}}</td><td>{{r.peak | number:2}}</td><td>{{r.last | number:2}}</td><td>{{r.points.length}}</td>
                        <td>{{$ctrl.date(r.points[r.points.length-1][0])}}</td>
                        <td><button class="button button-secondary" ng-click="$ctrl.snapshot(r.points[r.points.length-1][0])">查看快照</button></td>
                    </tr></tbody>
                </table></div>
            </section>
            <section class="card" ng-if="$ctrl.view.events.length">
                <h2 class="card-title">事件记录</h2>
                <div class="history-event" ng-repeat="e in $ctrl.view.events | orderBy:'-at'">
                    <time>{{$ctrl.date(e.at)}}</time><strong>{{$ctrl.kinds[e.kind] || e.kind}}</strong><span>{{e.resource}}</span><span>{{e.detail}}</span>
                    <button class="button button-secondary" ng-click="$ctrl.snapshot(e.at)">事件快照</button>
                </div>
            </section>
            <section class="card" ng-if="$ctrl.frame">
                <header class="card-header"><h2 class="card-title">诊断快照 · {{$ctrl.date($ctrl.frame.at)}}</h2>
                    <button class="button button-secondary" ng-click="$ctrl.frame=null">收起快照</button>
                </header>
                <div class="diag-outcomes"><span ng-repeat="(m,n) in $ctrl.frame.values['cluster/total']">{{$ctrl.label(m)}} <b>{{n | number:2}}</b></span></div>
                <p ng-if="!$ctrl.frame.diagnostics.length" class="form-hint">此时没有热点或慢请求采样。历史监控不会主动开启诊断。</p>
                <div ng-repeat="d in $ctrl.frame.diagnostics">
                    <h3>{{d.address}}</h3>
                    <p class="form-hint" ng-if="d.capture_id">批次 {{d.capture_id | limitTo:12}} · 1/{{d.sample_every}} · {{d.seconds | number:1}} 秒 · {{d.stable ? '窗口稳定' : '仅供参考'}}</p>
                    <div class="diag-scroll"><table class="diag-table" aria-label="历史诊断记录">
                        <thead><tr><th>类型</th><th>DB / slot</th><th>命令</th><th>指纹 / 结果</th><th>访问量 / 总耗时</th></tr></thead>
                        <tbody><tr ng-repeat="k in d.keys"><td>热点</td><td>{{k.db}} / {{k.slot}}</td><td>{{k.owner.command}}</td><td>{{k.id | limitTo:12}}</td><td>{{k.reads+k.writes}}</td></tr>
                        <tr ng-repeat="r in d.slow"><td>慢请求</td><td>{{r.db}} / {{r.slot}}</td><td>{{r.command}}</td><td>{{r.error_code || r.outcome}}</td><td>{{r.total_us}} µs</td></tr></tbody>
                    </table></div>
                </div>
            </section>
        </div>`,
    controller: ['Api', 'Format', '$scope', '$window','EngineMetricLabels', function (Api, Format, $scope, win,engineLabels) {
        const c = this;
        const base = '/api/topom/monitor/';
        let epoch = 0;
        let frameEpoch = 0;
        c.scopes = [
            ['cluster','集群','qps'], ['proxy','Proxy','qps'], ['server','Server','used_bytes'],
            ['group','Group','used_bytes'], ['slot','slot','key_qps'], ['command','命令','qps'],
            ['error','错误码','window_errors'], ['rule','规则','matched_per_second'], ['migration','迁移','pending_entries']
        ].map(([id, name, initial]) => ({id, name, initial}));
        const labels = {
            qps:'QPS', connections:'连接数', new_connections_per_second:'新建连接 / 秒', used_bytes:'已用内存 (B)', capacity_bytes:'容量 (B)',
            error_percent:'失败率 (%)', memory_percent:'内存使用率 (%)', input_bps:'输入 (B/s)', output_bps:'输出 (B/s)',
            key_qps:'键访问 / 秒', key_bytes_per_second:'键流量 (B/s)', pipeline_pending:'积压请求', primary:'主节点标记',
            lag_bytes:'复制积压 (B)', p99_us:'P99 (µs)', p99_max_us:'最大 P99 (µs)', avg_us:'平均耗时 (µs)',
            cpu_cores:'CPU 核数', cache_hit_percent:'缓存命中率 (%)', cache_resident_bytes:'缓存驻留 (B)', cache_budget_bytes:'缓存预算 (B)',
            cache_saved_requests_per_second:'缓存节省读取 / 秒',cache_served_bytes_per_second:'缓存命中字节 / 秒',cache_budget_rejects_per_second:'缓存预算拒绝 / 秒', matched_per_second:'规则命中 / 秒',
            rejected_per_second:'规则拒绝 / 秒', window_errors:'窗口错误数', pending_entries:'待处理条目',
            rate_reject_percent:'限流拒绝率 (%)', hit_percent:'命中率 (%)', qps_remaining:'剩余请求额度'
        };
        c.kinds = {cache:'缓存规则', diagnostics:'诊断采样', disconnect:'连接控制', auth_unlock:'手动解锁', offline:'探测失败', recovered:'恢复', restart:'重启', primary:'主节点切换', replication:'复制状态',
            policy:'策略版本', acl:'ACL 版本', qps_limit:'限流变更', slot_queue:'slot 迁移队列', migration:'迁移状态'};
        c.label = key => labels[key] || engineLabels[key] || key;
        c.size = Format.bytes;
        c.date = sec => sec ? new Date(sec * 1000).toLocaleString() : '—';
        const selected = () => Object.keys(c.target).filter(t => c.target[t]);
        c.selectedCount = () => selected().length;
        c.changeScope = () => {
            c.metric = c.scopes.find(x => x.id === c.scope).initial;
            c.metrics = [c.metric];
            c.target = Object.create(null);
            return c.load();
        };
        function align(points, offset, step) {
            const data = [];
            let last;
            for (const [at, value] of points) {
                if (last && at-last > Math.max(610, 2*step)) data.push([(last + step + offset)*1000, null]);
                data.push([(at+offset)*1000, value]);
                last = at;
            }
            return data;
        }
        c.load = () => {
            const names = selected();
            if (names.length > 20) { c.error = '最多选择 20 个资源。'; return; }
            const q = new URLSearchParams({scope:c.scope, metric:c.metric, compare:c.compare, top:c.top});
            names.forEach(n => q.append('name', n));
            if (c.range === 'custom') {
                if (!c.start || !c.end || c.end<=c.start || c.end-c.start>2592000000) {
                    c.error = '请选择 30 天以内的有效时间段。';
                    return;
                }
                q.set('from', Math.floor(c.start.getTime()/1000));
                q.set('to', Math.floor(c.end.getTime()/1000));
            } else q.set('range', c.range);
            const id = ++epoch;
            ++frameEpoch;
            c.error = '';
            c.busy = true;
            c.frame = null;
            const path = base + 'history/{xauth}?' + q;
            return Api.request('GET', c.product, path).then(v => {
                if (id !== epoch) return;
                c.view = v;
                c.scopeText = c.scopes.find(x => x.id === v.scope)?.name || '';
                c.metrics = [...new Set([c.metric, ...(v.metrics || [])])];
                c.lines = [];
                c.hasComparison = false;
                for (const row of v.rows || []) {
                    c.lines.push({name:row.name, data:align(row.points, 0, v.step)});
                    if (row.compare?.length) {
                        c.hasComparison = true;
                        c.lines.push({name:row.name + ' · 同期', data:align(row.compare, v.offset, v.step), comparison:true});
                    }
                }
                if (v.from && v.to) { q.set('from', v.from); q.set('to', v.to); q.delete('range'); }
                c.exportPath = base + 'history/{xauth}?' + q + '&format=csv';
            }).catch(e => {
                if (id === epoch) { c.error = Api.errorMessage(e); c.view = null; }
            }).finally(() => { if (id === epoch) c.busy = false; });
        };
        c.snapshot = at => {
            const id = ++frameEpoch;
            c.error = '';
            c.frame = null;
            Api.request('GET', c.product, base + 'snapshot/{xauth}?at=' + at).then(f => {
                if (id === frameEpoch) c.frame = f;
            }).catch(e => { if (id === frameEpoch) c.error = Api.errorMessage(e); });
        };
        c.export = () => {
            const id = epoch;
            return Api.request('GET', c.product, c.exportPath, null, {responseType:'text', transformResponse:angular.identity}).then(data => {
                if (id !== epoch) return;
                const link = win.document.createElement('a');
                const url = win.URL.createObjectURL(new Blob(['\uFEFF',data], {type:'text/csv;charset=utf-8'}));
                link.download = 'kibikv-history.csv';
                link.href = url;
                link.click();
                win.setTimeout(() => win.URL.revokeObjectURL(url), 1000);
            }).catch(e => { if (id === epoch) c.error = Api.errorMessage(e); });
        };
        c.$onChanges = () => {
            c.scope = 'cluster';
            c.range = '1h';
            c.compare = 'none';
            c.top = 8;
            c.start = c.end = c.view = null;
            c.changeScope();
        };
        c.$onDestroy = () => { ++epoch; ++frameEpoch; };
        $scope.$on('cluster:refreshRequested', (e, p) => { if (!c.busy && p?.product===c.product) c.load(); });
    }]
});

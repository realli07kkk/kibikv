'use strict';

dashboard.component('diagnosticsPage', {
    bindings: {product: '<', sectionId: '<'},
    controller: ['Router', function (Router) {
        this.select = name => Router.go(this.product,'diagnostics',name==='latency'?'':name);
        this.$onChanges = changes => {
            this.tab = ['engine','trace','traffic','cache','sessions','logs','report'].includes(this.sectionId) ? this.sectionId : 'latency';
            if (changes.product || this.tab!=='cache') this.candidate=null;
        };
        this.openCache = key => { this.candidate=key; this.select('cache'); };
    }],
    template: `
        <div class="diagnostics-page" help-topic="{{$ctrl.tab}}">
            <page-header title="在线诊断" description="对照请求延迟、slot 负载和节点采样，定位影响集群的流量。"></page-header>
            <div class="tabs" aria-label="诊断视图">
                <button type="button" class="tab-button" ng-class="{active: $ctrl.tab === 'latency'}" ng-click="$ctrl.select('latency')">请求延迟</button>
                <button type="button" class="tab-button" ng-class="{active:$ctrl.tab==='engine'}" ng-click="$ctrl.select('engine')">内核诊断</button>
                <button type="button" class="tab-button" ng-class="{active: $ctrl.tab === 'trace'}" ng-click="$ctrl.select('trace')">条件追踪</button>
                <button type="button" class="tab-button" ng-class="{active: $ctrl.tab === 'traffic'}" ng-click="$ctrl.select('traffic')">热点与流量</button>
                <button type="button" class="tab-button" ng-class="{active: $ctrl.tab === 'cache'}" ng-click="$ctrl.openCache(null)">限时热键缓存</button>
                <button type="button" class="tab-button" ng-class="{active: $ctrl.tab === 'sessions'}" ng-click="$ctrl.select('sessions')">客户端会话</button>
                <button type="button" class="tab-button" ng-class="{active: $ctrl.tab === 'logs'}" ng-click="$ctrl.select('logs')">Server 日志</button>
                <button type="button" class="tab-button" ng-class="{active:$ctrl.tab==='report'}" ng-click="$ctrl.select('report')">健康诊断报告</button>
            </div>
            <engine-diagnostics ng-if="$ctrl.tab==='engine'" product="$ctrl.product"></engine-diagnostics>
            <health-report ng-if="$ctrl.tab==='report'" product="$ctrl.product"></health-report>
            <server-logs-panel ng-if="$ctrl.tab === 'logs'" product="$ctrl.product"></server-logs-panel>
            <sessions-panel ng-if="$ctrl.tab === 'sessions'" product="$ctrl.product"></sessions-panel>
            <latency-panel ng-if="$ctrl.tab === 'latency'" product="$ctrl.product"></latency-panel>
            <request-trace ng-if="$ctrl.tab === 'trace'" product="$ctrl.product"></request-trace>
            <traffic-panel ng-if="$ctrl.tab === 'traffic'" product="$ctrl.product" on-cache="$ctrl.openCache(key)"></traffic-panel>
            <cache-rules-panel ng-if="$ctrl.tab === 'cache'" product="$ctrl.product" candidate="$ctrl.candidate"></cache-rules-panel>
        </div>`
});

dashboard.component('latencyPanel', {
    bindings: {product: '<'},
    template: `
        <div class="diag-stack" aria-label="延迟诊断">
            <section class="card">
                <header class="card-header">
                    <div>
                        <h2 class="card-title">请求延迟</h2>
                        <p ng-if="$ctrl.view" aria-live="polite">采样中 {{$ctrl.view.active}} / {{$ctrl.view.proxies.length || 0}} 个 Proxy　·　{{$ctrl.at}} 更新</p>
                    </div>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy">
                        <ui-icon name="refresh" size="15"></ui-icon>刷新诊断
                    </button>
                </header>
                <form name="policy" class="diag-controls" ng-submit="policy.$valid && $ctrl.load($ctrl.draft)">
                    <label class="form-label">采样分母（1/N）
                        <input class="form-control" type="number" id="latency-rate" min="1" max="1000000" required ng-model="$ctrl.draft.sample_every">
                    </label>
                    <label class="form-label">慢请求阈值（µs）
                        <input class="form-control" type="number" id="latency-threshold" min="1" max="60000000" required ng-model="$ctrl.draft.slow_us">
                    </label>
                    <label class="form-label">采样时长（秒）
                        <input class="form-control" type="number" min="10" max="3600" required ng-model="$ctrl.draft.seconds">
                    </label>
                    <button class="button button-primary" ng-disabled="policy.$invalid || $ctrl.busy || !$ctrl.view.proxies.length">
                        {{$ctrl.view.active ? '重新采样' : '开始采样'}}
                    </button>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.clear()" ng-disabled="$ctrl.busy || !$ctrl.view.proxies.length">停止并清空</button>
                </form>
                <p class="form-hint">重新采样会重置当前窗口。到期保留末次结果，停止会清空。高流量建议先用 1/100 采样。</p>
                <div class="inline-alert inline-alert--error" ng-if="$ctrl.error" role="alert">{{$ctrl.error}}</div>
                <div class="inline-alert inline-alert--warning" ng-if="$ctrl.view.proxies.length && !$ctrl.view.comparable" role="status">
                    部分 Proxy 失联、采样比例或时间不一致。汇总只代表收到的样本。
                </div>
                <div class="diag-scroll" ng-if="$ctrl.view.proxies.length">
                    <table class="diag-table" aria-label="Proxy 采样范围">
                        <thead><tr><th>Proxy</th><th>状态</th><th>采样</th><th>窗口</th><th>样本</th><th>P99 (µs)</th><th>丢弃</th><th>到期</th></tr></thead>
                        <tbody><tr ng-repeat="p in $ctrl.view.proxies">
                            <td>{{p.address}}</td><td>{{$ctrl.label[p.status]}}</td><td>{{p.sample_every ? '1/' + p.sample_every : '—'}}</td>
                            <td>{{p.window_end ? $ctrl.time(p.window_start) + ' – ' + $ctrl.time(p.window_end) : '—'}}</td>
                            <td>{{p.summary.samples | number}}</td><td>{{p.summary.samples ? p.summary.p99_us : '—'}}</td>
                            <td>{{p.dropped}}</td><td>{{p.expires_at ? $ctrl.time(p.expires_at) : '—'}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <p class="form-hint" ng-if="$ctrl.view && !$ctrl.view.proxies.length">当前没有注册的 Proxy。</p>
            </section>
            <section class="card" ng-if="$ctrl.view.stages.total">
                <header class="card-header">
                    <div><h2 class="card-title">延迟分布 · 微秒</h2><p>色条按本表最大 P99 缩放。各阶段的分位数不可直接相加。</p></div>
                    <select class="form-control diag-filter" aria-label="延迟分组" ng-model="$ctrl.dimension" ng-change="$ctrl.group()">
                        <option value="stages">请求阶段</option><option value="commands">按命令</option><option value="groups">按 Group</option><option value="backends">按最后完成的后端</option>
                    </select>
                </header>
                <div class="diag-scroll"><table class="diag-table" aria-label="延迟分布">
                    <thead><tr><th>维度</th><th>样本</th><th>P50</th><th>P95</th><th>P99</th><th>P99.9</th><th>最大值</th></tr></thead>
                    <tbody><tr ng-repeat="r in $ctrl.rows track by r.name">
                        <td>{{r.name}}</td><td>{{r.samples | number}}</td><td>{{r.p50_us | number}}</td><td>{{r.p95_us | number}}</td>
                        <td class="diag-p99"><span ng-style="{width:r.width}"></span><b>{{r.p99_us | number}}</b></td>
                        <td>{{r.p999_us | number}}</td><td>{{r.max_us | number}}</td>
                    </tr></tbody>
                </table></div>
                <div class="diag-outcomes"><span ng-repeat="(name,n) in $ctrl.view.outcomes">{{ $ctrl.label[name] || name }} <b>{{n | number}}</b></span></div>
            </section>
            <section class="card" ng-if="$ctrl.view">
                <header class="card-header"><div><h2 class="card-title">异常命令与错误码</h2>
                    <p>报告节点 {{$ctrl.view.error_sources || 0}} / {{$ctrl.view.proxies.length}}。按该命令的采样次数计算，未报告节点不计入分母。</p></div>
                    <label>错误码筛选 <select class="form-control diag-filter" ng-model="$ctrl.code" ng-options="k for k in $ctrl.codes">
                        <option value="">全部错误码</option>
                    </select></label>
                </header>
                <p ng-if="!$ctrl.view.errors.length" class="form-hint">当前窗口未收到错误样本。请先确认采样及节点覆盖率。</p>
                <div class="diag-outcomes"><span ng-repeat="(code,n) in $ctrl.view.error_counts">{{code}} <b>{{n | number}}</b></span></div>
                <div class="diag-scroll" ng-if="$ctrl.view.errors.length"><table class="diag-table" aria-label="异常命令排行">
                    <thead><tr><th>命令</th><th>错误码</th><th>错误次数</th><th>命令样本</th><th>占比</th></tr></thead>
                    <tbody><tr ng-repeat="r in $ctrl.view.errors" ng-if="!$ctrl.code || $ctrl.code===r.code">
                        <td>{{r.command}}</td><td>{{r.code}}</td><td>{{r.count | number}}</td>
                        <td>{{r.samples | number}}</td><td>{{r.samples ? (100*r.count/r.samples | number:2) + '%' : '—'}}</td>
                    </tr></tbody>
                </table></div>
                <details class="diag-details" ng-if="$ctrl.view.errors.length"><summary>按节点查看错误码</summary>
                    <div class="diag-outcomes" ng-repeat="p in $ctrl.view.proxies"><strong>{{p.address}}</strong>
                        <span ng-repeat="(key,n) in p.error_counts" ng-if="!$ctrl.code || $ctrl.code===key">{{key}} {{n}}</span>
                    </div>
                </details>
            </section>
            <section class="card" ng-if="$ctrl.view">
                <header class="card-header"><div><h2 class="card-title">慢请求 · 最近 128 条</h2>
                    <p>从收到完整命令到写回客户端。拆分请求按最后完成的分支归因，时间单位为微秒。</p></div></header>
                <p class="form-hint" ng-if="!$ctrl.view.slow.length">当前窗口没有达到慢请求阈值的样本。</p>
                <div class="diag-scroll" ng-if="$ctrl.view.slow.length"><table class="diag-table" aria-label="慢请求">
                    <thead><tr><th>时间</th><th>命令</th><th>总耗时</th><th>路由</th><th>排队</th><th>往返</th><th>保序</th><th>写回</th>
                        <th>结果</th><th>错误码</th><th>DB</th><th>slot</th><th>分支数</th><th>Group</th><th>后端</th><th>Proxy</th></tr></thead>
                    <tbody><tr ng-repeat="r in $ctrl.view.slow">
                        <td>{{r.at_ms | date:'HH:mm:ss.sss'}}</td><td>{{r.command}}</td><td><b>{{r.total_us | number}}</b></td>
                        <td>{{r.route_us}}</td><td>{{r.queue_us}}</td><td>{{r.roundtrip_us}}</td><td>{{r.ordered_wait_us}}</td><td>{{r.write_us}}</td>
                        <td>{{$ctrl.label[r.outcome] || r.outcome}}</td><td>{{r.error_code || "—"}}</td><td>{{r.db}}</td><td>{{r.slot >= 0 ? r.slot : '—'}}</td>
                        <td>{{r.branches}}</td><td>{{r.group || '—'}}</td><td>{{r.backend || '本地'}}</td><td>{{r.proxy}}</td>
                    </tr></tbody>
                </table></div>
            </section>
            <section class="card" ng-if="$ctrl.view.engines.length">
                <header class="card-header">
                    <div><h2 class="card-title">节点独立探测</h2>
                        <p>Dashboard 单次 PING 往返与 Valkey 累计执行分位数来自不同窗口，单位均为微秒。</p></div>
                    <select ng-if="$ctrl.ops.length" class="form-control diag-filter" ng-model="$ctrl.op" ng-options="op for op in $ctrl.ops" aria-label="引擎命令"></select>
                </header>
                <div class="diag-scroll"><table class="diag-table" aria-label="引擎响应">
                    <thead><tr><th>Group</th><th>节点</th><th>角色</th><th>采集</th><th>PING</th><th>{{$ctrl.op}} 执行分位</th></tr></thead>
                    <tbody><tr ng-repeat="n in $ctrl.view.engines"><td>{{n.group}}</td><td>{{n.address}}</td>
                        <td>{{n.role === 'primary' ? '主库' : '副本'}}</td><td>{{$ctrl.label[n.status] || n.status}}</td>
                        <td>{{n.status === 'unavailable' || n.status === 'timeout' ? '—' : n.ping_us}}</td><td>{{n.execution[$ctrl.op] || '—'}}</td>
                    </tr></tbody>
                </table></div>
            </section>
        </div>`,
    controller: ['Api', 'Format', '$scope', function (Api, Format, $scope) {
        const ctrl = this;
        const path = '/api/topom/diagnostics/latency/{xauth}';
        let generation = 0;
        ctrl.label = {
            active: '采样中', expired: '已到期', off: '关闭', unavailable: '未响应', timeout: '超时',
            ok: '成功', info_unavailable: 'INFO 不可用', no_samples: '无样本', local_ok: '本地成功',
            local_error: '本地错误', rate_limited: '限流', policy_denied: '命令策略拒绝', backend_io: '后端通信失败', backend_error: '后端错误', output_error: '写回失败'
        };
        const stages = {total: '全程', route: '路由与本地处理', queue: '后端排队', roundtrip: '后端往返', ordered_wait: '保序与合并', write: '客户端写回'};
        ctrl.time = seconds => Format.time(seconds * 1000);
        ctrl.group = () => {
            const source = ctrl.view[ctrl.dimension] || {};
            const phase = ctrl.dimension === 'stages';
            const keys = phase ? Object.keys(stages).filter(k => source[k]) :
                Object.keys(source).sort((a, b) => source[b].p99_us - source[a].p99_us);
            const scale = Math.max(1, ...keys.map(k => source[k].p99_us));
            ctrl.rows = keys.map(k => ({name: phase ? stages[k] : k, ...source[k], width: (100 * source[k].p99_us / scale) + '%'}));
        };
        ctrl.load = body => {
            if (ctrl.busy || !ctrl.product) { return; }
            const ticket = ++generation;
            const product = ctrl.product;
            ctrl.busy = true;
            ctrl.error = '';
            const read = () => Api.request('GET', product, path);
            const action = body ? Api.request('PUT', product, path, angular.copy(body)).then(read) : read();
            return action.then(data => {
                if (ticket !== generation) { return; }
                ctrl.view = data;
                ctrl.at = ctrl.time(data.at);
                ctrl.codes = Object.keys(data.error_counts || {}).sort();
                if (!ctrl.codes.includes(ctrl.code)) ctrl.code = null;
                ctrl.ops = [...new Set((data.engines || []).flatMap(n => Object.keys(n.execution || {})))].sort();
                if (!ctrl.ops.includes(ctrl.op)) { ctrl.op = ctrl.ops.includes('GET') ? 'GET' : ctrl.ops[0]; }
                ctrl.group();
            }).catch(error => {
                if (ticket === generation) {
                    ctrl.error = (body ? '写入或回读失败，请刷新核对各节点。' : '读取失败，已保留上次结果。') + Api.errorMessage(error);
                }
            }).finally(() => { if (ticket === generation) { ctrl.busy = false; } });
        };
        ctrl.clear = () => ctrl.load({sample_every: 0, seconds: 0, slow_us: 0});
        ctrl.$onChanges = () => {
            generation++;
            ctrl.dimension = 'stages';
            ctrl.draft = {sample_every: 100, seconds: 300, slow_us: 5000};
            ctrl.view = null;
            ctrl.busy = false;
            ctrl.load();
        };
        ctrl.$onDestroy = () => { generation++; };
        $scope.$on('cluster:refreshRequested', (e, payload) => {
            if (payload && payload.product === ctrl.product) { ctrl.load(); }
        });
    }]
});

'use strict';

consoleApp.component('trafficPanel', {
    bindings: {product: '<', onCache: '&'},
    template: `
        <div class="diag-stack traffic-panel" aria-label="热点与流量">
            <section class="card">
                <header class="card-header">
                    <div><h2 class="card-title">热点采集</h2>
                        <p ng-if="$ctrl.v" aria-live="polite">采样中 {{$ctrl.v.active}} / {{$ctrl.v.proxies.length || 0}} 个 Proxy　·　后端已启用 {{$ctrl.v.collecting_nodes}} / {{$ctrl.v.nodes.length || 0}}　·　{{$ctrl.time($ctrl.v.at_ms)}} 更新</p></div>
                    <div class="card-actions">
                        <label><input type="checkbox" ng-model="$ctrl.live" ng-change="$ctrl.schedule()"> 每 5 秒刷新</label>
                        <button type="button" class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy"><ui-icon name="refresh" size="15"></ui-icon>刷新热点</button>
                    </div>
                </header>
                <form name="capture" class="diag-controls" ng-submit="capture.$valid && $ctrl.load($ctrl.policy)">
                    <label class="form-label">键采样分母（1/N）<input type="number" class="form-control" id="hot-rate" min="1" max="1000000" required ng-model="$ctrl.policy.sample_every"></label>
                    <label class="form-label">持续时间（秒）<input type="number" class="form-control" min="10" max="3600" required ng-model="$ctrl.policy.seconds"></label>
                    <label class="form-label">回看窗口<select class="form-control" ng-model="$ctrl.window" ng-change="$ctrl.load()" ng-disabled="$ctrl.busy">
                        <option value="10">最近 10 秒</option><option value="30">最近 30 秒</option><option value="60">最近 60 秒</option>
                    </select></label>
                    <button class="button button-primary" ng-disabled="$ctrl.busy || capture.$invalid || !$ctrl.v.proxies.length">{{$ctrl.v.active ? '重新采集' : '开始采集'}}</button>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.load({sample_every:0, seconds:0})" ng-disabled="$ctrl.busy || !$ctrl.v.proxies.length">停止并清空</button>
                </form>
                <p class="form-hint">仅更改 Proxy 采集。重启采集会清空当前窗口、更新键指纹。Valkey 只读探测，无需开启 Proxy 采集。</p>
                <div class="inline-alert inline-alert--error" ng-if="$ctrl.error" role="alert">{{$ctrl.error}}</div>
                <div class="inline-alert inline-alert--warning" ng-if="$ctrl.v && (!$ctrl.v.comparable && $ctrl.v.sample_every || $ctrl.stale)" role="status">
                    {{$ctrl.stale ? '当前快照已过期，请刷新。' : $ctrl.v.topology_changed ? '拓扑已变更，请重新采集。' : '部分代理未采集、采样已到期、存在丢弃或时间不齐。当前结果仅供排查。'}}
                </div>
                <details ng-if="$ctrl.v.proxies.length" class="diag-details">
                    <summary>查看采集范围及节点状态　·　拓扑 {{$ctrl.v.topology | limitTo:12}}</summary>
                    <div class="diag-scroll"><table class="diag-table" aria-label="流量覆盖">
                        <thead><tr><th>Proxy</th><th>状态</th><th>分母</th><th>请求</th><th>丢弃</th><th>开始</th><th>截止</th><th>到期</th><th>路由版本</th></tr></thead>
                        <tbody><tr ng-repeat="p in $ctrl.v.proxies"><td>{{p.address}}</td><td>{{$ctrl.status[p.status]}}</td>
                            <td>{{p.sample_every || '—'}}</td><td>{{p.requests}}</td><td>{{p.dropped}}</td>
                            <td>{{$ctrl.time(p.start_ms)}}</td><td>{{$ctrl.time(p.end_ms)}}</td><td>{{$ctrl.time(p.expires_ms)}}</td><td>{{p.topology_version}}{{p.topology_changed ? ' · 已变更' : ''}}</td>
                        </tr></tbody>
                    </table></div>
                </details>
            </section>

            <section class="card" ng-show="$ctrl.v.sample_every">
                <header class="card-header">
                    <div><h2 class="card-title">slot 热力图 · 1024 个 slot</h2><p>每行 64 个 slot。颜色越深，当前指标越高。选中 slot 可筛选下方热键。</p></div>
                    <select class="form-control diag-filter" ng-model="$ctrl.metric" ng-change="$ctrl.draw()" aria-label="热力指标"
                        ng-options="opt.key as opt.text for opt in $ctrl.metrics"></select>
                </header>
                <div class="traffic-summary">
                    <div><span>客户端请求</span><strong>{{$ctrl.v.totals.requests | number}}</strong></div>
                    <div><span>键访问</span><strong>{{$ctrl.visits($ctrl.v.totals) | number}}</strong></div>
                    <div><span>缓存命中</span><strong>{{$ctrl.v.totals.cache_hits | number}}</strong></div>
                    <div><span>GET / MGET 空值</span><strong>{{$ctrl.v.totals.nil_reads | number}}</strong></div>
                    <div><span>已按 slot 统计的流量</span><strong>{{$ctrl.size($ctrl.v.totals.input + $ctrl.v.totals.output)}}</strong></div>
                    <div><span>未拆分流量</span><strong>{{$ctrl.size($ctrl.v.totals.unassigned_input + $ctrl.v.totals.unassigned_output)}}</strong></div>
                </div>
                <canvas class="traffic-grid" width="1024" height="256" tabindex="0" ng-click="$ctrl.pick($event)" ng-keydown="$ctrl.move($event)"
                    ng-mousemove="$ctrl.hover($event)" ng-mouseleave="$ctrl.draw()" aria-label="slot 热力图，方向键移动，Esc 清除选择"></canvas>
                <div class="traffic-caption">
                    <div ng-if="$ctrl.focus" aria-live="polite">slot <b>{{$ctrl.focus.id}}</b> · Group {{$ctrl.focus.group}} · 读 {{$ctrl.focus.reads}} · 写 {{$ctrl.focus.writes}} ·
                        入 {{$ctrl.size($ctrl.focus.input)}} · 出 {{$ctrl.size($ctrl.focus.output)}} · P99 {{$ctrl.focus.samples ? $ctrl.focus.p99_us + ' µs' : '—'}} {{$ctrl.focus.unstable ? ' · 归属不稳定' : ''}}</div>
                    <div class="traffic-scale">0 <i></i> {{$ctrl.maxLabel}}</div>
                </div>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="分组负载"><thead><tr><th>Group</th><th>活跃 slot / slot 数</th><th>读</th><th>写</th><th>输入</th><th>输出</th><th>最忙 slot</th><th>访问占比</th></tr></thead>
                    <tbody><tr ng-repeat="g in $ctrl.v.groups">
                        <td>{{g.group || '未分配'}}</td><td>{{g.active_slots}} / {{g.slots}}</td><td>{{g.reads | number}}</td><td>{{g.writes | number}}</td>
                        <td>{{$ctrl.size(g.input)}}</td><td>{{$ctrl.size(g.output)}}</td>
                        <td><button class="button button-text" type="button" ng-if="g.busiest >= 0" ng-click="$ctrl.select(g.busiest)">{{g.busiest}}</button></td>
                        <td>{{$ctrl.share(g)}}</td></tr></tbody></table>
                </div>
                <p class="form-hint">slot 按实际访问键数统计。一个批量请求可访问多个键。slot P99 按采样键记录到有序回复就绪，批量中的键共享耗时。</p>
                <details class="diag-details"><summary>按 10 秒分桶查看趋势</summary>
                    <div class="diag-scroll"><table class="diag-table"><thead><tr><th>桶起点</th><th>请求</th><th>读</th><th>写</th><th>流量</th><th>缓存命中</th><th>空值</th></tr></thead>
                    <tbody><tr ng-repeat="x in $ctrl.v.series"><td>{{$ctrl.time(x.start * 1000)}}</td><td>{{x.requests}}</td><td>{{x.reads}}</td><td>{{x.writes}}</td>
                        <td>{{$ctrl.size(x.input+x.output)}}</td><td>{{x.cache_hits}}</td><td>{{x.nil_reads}}</td></tr></tbody></table></div>
                </details>
            </section>
            <section class="card" ng-if="$ctrl.v.sample_every">
                <header class="card-header"><div><h2 class="card-title">Proxy 热键候选</h2>
                    <p>已采样 {{$ctrl.v.totals.sampled | number}} 次键访问，候选替换 {{$ctrl.v.totals.replacements | number}} 次。仅展示本轮保留的样本计数，最多 256 项。</p></div></header>
                <div class="diag-controls">
                    <label class="form-label">排序<select class="form-control" ng-model="$ctrl.order" ng-change="$ctrl.filter()"
                        ng-options="m.key as m.text for m in $ctrl.orders"></select></label>
                    <label class="form-label">Group<select class="form-control" ng-model="$ctrl.group" ng-change="$ctrl.filter()"
                        ng-options="g.group as g.group for g in $ctrl.v.groups"><option value="">全部</option></select></label>
                    <label class="form-label">DB<input type="number" class="form-control" min="0" ng-model="$ctrl.db" ng-change="$ctrl.filter()" placeholder="全部"></label>
                    <label class="form-label">slot<input type="number" min="0" max="1023" class="form-control" ng-model="$ctrl.slot" ng-change="$ctrl.draw()" placeholder="全部"></label>
                    <label class="form-label">调用方或命令<input class="form-control" ng-model="$ctrl.query" ng-change="$ctrl.filter()" placeholder="用户、命令、指纹"></label>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.reset()">清除筛选</button>
                </div>
                <div class="diag-outcomes" ng-repeat="p in $ctrl.v.proxies" ng-if="p.memory">
                    <span>内存确认 · {{p.address}} · DB {{p.memory.db}} · <code>{{p.memory.id | limitTo:12}}</code></span>
                    <strong>{{p.memory.status==='ok' ? $ctrl.size(p.memory.bytes) : $ctrl.memoryState[p.memory.status]}}</strong>
                    <span>{{$ctrl.time(p.memory.at_ms)}}</span>
                </div>
                <p class="form-hint" ng-if="$ctrl.checking">等待下一次匹配访问，最多 30 秒。每 5 秒自动查询状态。</p>
                <div class="diag-scroll" ng-if="$ctrl.keys.length">
                    <table class="diag-table" aria-label="热键候选"><thead><tr>
                        <th>键指纹</th><th>DB</th><th>slot</th><th>Group</th><th>读 / 写</th><th>命中 / 空值</th><th>流量</th><th>最大请求</th><th>最大回复</th>
                        <th>最慢 (µs)</th><th>调用方候选</th><th>命令</th><th>处理建议</th><th>内存</th>
                    </tr></thead>
                    <tbody><tr ng-repeat="k in $ctrl.keys track by k.id + ':' + k.db">
                        <td><code title="{{k.id}}">{{k.id | limitTo:12}}</code></td>
                        <td>{{k.db}}</td><td>{{k.slot}}</td><td>{{k.group}}</td><td>{{k.reads}} / {{k.writes}}</td>
                        <td>{{k.cache_hits}} / {{k.nil_reads}}</td><td>{{$ctrl.size(k.input+k.output)}}</td><td>{{$ctrl.size(k.max_request)}}</td><td>{{$ctrl.size(k.max_reply)}}</td>
                        <td>{{k.max_us}}</td><td>{{k.owner.user}}</td><td>{{k.owner.command}}</td><td><button type="button" class="button button-text" ng-if="k.suggestion === 'cache_candidate'"
                            ng-click="$ctrl.onCache({key:k})" ng-disabled="$ctrl.stale || !$ctrl.v.comparable">可评估短缓存</button>
                            <span ng-if="k.suggestion !== 'cache_candidate'">{{$ctrl.advice[k.suggestion]}}</span></td>
                        <td><button class="button button-secondary" ng-click="$ctrl.inspect(k)"
                            ng-disabled="$ctrl.busy || $ctrl.stale || !k.source_token || !$ctrl.v.comparable || !$ctrl.v.capture_id">确认内存</button></td>
                    </tr></tbody></table>
                </div>
                <p class="form-hint" ng-if="!$ctrl.keys.length">当前窗口或筛选范围内暂无候选。确认采样比例和请求量后刷新。</p>
                <p class="form-hint">同一键的调用方和命令按样本多数投票推测。未启用 ACL 的请求归为 (shared)。缓存仅适用于允许短暂旧值的读场景。</p>
                <details class="diag-details"><summary>大请求和大回复排行</summary>
                    <p class="form-hint">整条采样命令的网络字节数。多键请求按整批展示，不代表单键常驻内存。</p>
                    <select class="form-control diag-filter" aria-label="排行类型" ng-model="$ctrl.large">
                        <option value="large_requests">请求最大</option><option value="large_replies">回复最大</option>
                    </select>
                    <div class="diag-scroll"><table class="diag-table" aria-label="大请求和大回复">
                        <thead><tr><th>时间</th><th>Proxy</th><th>账号</th><th>DB</th><th>命令</th><th>键数</th><th>slot</th><th>请求</th><th>回复</th></tr></thead>
                        <tbody><tr ng-repeat="x in $ctrl.v[$ctrl.large]">
                            <td>{{$ctrl.time(x.at_ms)}}</td><td>{{x.proxy}}</td><td>{{x.user}}</td><td>{{x.db}}</td><td>{{x.command}}</td>
                            <td>{{x.keys}}</td><td>{{x.slot < 0 ? '多键' : x.slot}}</td><td>{{$ctrl.size(x.input)}}</td><td>{{$ctrl.size(x.output)}}</td>
                        </tr></tbody>
                    </table></div>
                </details>
                <details class="diag-details"><summary>按调用方、DB 和命令查看请求</summary>
                    <div class="diag-scroll"><table class="diag-table"><thead><tr><th>调用方</th><th>DB</th><th>命令</th><th>请求</th><th>键访问</th><th>输入</th><th>输出</th><th>空值</th></tr></thead>
                    <tbody><tr ng-repeat="x in $ctrl.v.clients"><td>{{x.user}}</td><td>{{x.db}}</td><td>{{x.command}}</td><td>{{x.requests}}</td><td>{{$ctrl.visits(x)}}</td>
                        <td>{{$ctrl.size(x.input)}}</td><td>{{$ctrl.size(x.output)}}</td><td>{{x.nil_reads}}</td></tr></tbody></table></div>
                </details>
            </section>
            <section class="card" ng-if="$ctrl.v">
                <header class="card-header"><div><h2 class="card-title">Valkey 节点采样</h2>
                    <p>HOTKEYS GET 返回上一完整窗口的估算 QPS。各节点窗口独立，可能包含空查询，不与 Proxy 计数相加。</p></div></header>
                <div class="diag-scroll"><table class="diag-table" aria-label="Valkey 节点采样">
                    <thead><tr><th>节点</th><th>Group</th><th>角色</th><th>状态</th><th>采样率</th><th>窗口</th><th>采集</th><th>CPU 核</th><th>入 / 出 (KB/s)</th><th>内存</th><th>指标时间</th></tr></thead>
                    <tbody><tr ng-repeat="n in $ctrl.v.nodes"><td>{{n.address}}</td><td>{{n.group}}</td>
                        <td>{{n.role === 'primary' ? '主库' : '读副本'}}</td><td>{{$ctrl.nodeStatus(n)}}</td>
                        <td>{{n.top_k ? n.sample_percent + '%' : '—'}}</td><td>{{n.top_k ? n.window_seconds + ' s' : '—'}}</td>
                        <td>{{$ctrl.time(n.collected_ms)}}</td><td>{{n.cpu_cores == null ? '—' : (n.cpu_cores | number:3)}}</td>
                        <td>{{n.input_kbps || '—'}} / {{n.output_kbps || '—'}}</td><td>{{n.stats_ms ? $ctrl.size(n.used_bytes) : '—'}}</td><td>{{$ctrl.time(n.stats_ms)}}</td>
                    </tr></tbody>
                </table></div>
                <div class="diag-scroll" ng-if="$ctrl.nodeKeys.length"><table class="diag-table" aria-label="节点候选">
                    <thead><tr><th>键指纹</th><th>DB</th><th>slot</th><th>Group</th><th>节点</th><th>估算 QPS</th><th>归属</th></tr></thead>
                    <tbody><tr ng-repeat="x in $ctrl.nodeKeys"><td><code title="{{x.id}}">{{x.id | limitTo:12}}</code></td><td>{{x.db}}</td><td>{{x.slot}}</td>
                        <td>{{x.node.group}}</td><td>{{x.node.address}}</td><td>{{x.qps}}</td><td>{{x.mismatch ? '与当前拓扑不符' : '匹配'}}</td></tr></tbody>
                </table></div>
                <p class="form-hint" ng-if="!$ctrl.nodeKeys.length">没有已完成窗口的热点。确认后端 hotkeys-top-k 大于 0，并检查管理身份的只读权限。</p>
            </section>
        </div>`,
    controller: ['Api', 'Format', 'VisibleTimeout', '$element', '$scope', 'Confirm', function (Api, Format, schedule, $element, $scope, Confirm) {
        const ctrl = this;
        let ticket = 0;
        let timer;
        const tones = ['#e7edf2', '#c2e8de', '#89d6c5', '#41bbab', '#169f94', '#077e7c', '#075356', '#ee8a32', '#b24318'];
        ctrl.advice = {
            observe: '继续观察', large_reply: '大回复，检查并发', large_request: '大请求，检查写入与批量大小', negative: '排查重复回源', split_writes: '写热点，考虑拆键',
            cache_candidate: '可评估短缓存', cached: '检查缓存收益', errors: '优先排查错误'
        };
        ctrl.status = {
            ok: '已采集', empty: '空窗口', disabled: '未启用', unsupported_or_denied: '读取失败或无权限', too_many: '超出采集上限',
            timeout: '超时', unavailable: '失联', active: '采集中', off: '关闭', expired: '已到期', different_capture: '采集批次不同'
        };
        ctrl.metrics = [
            {key: 'visits', text: '键访问'}, {key: 'reads', text: '读次数'}, {key: 'writes', text: '写次数'},
            {key: 'bytes', text: '流量'}, {key: 'nil_reads', text: '空值'}, {key: 'cache_hits', text: '缓存命中'},
            {key: 'p99_us', text: 'P99 (µs)'}
        ];
        ctrl.orders = ctrl.metrics.slice(0, -1).concat([{key: 'max_request', text: '最大请求'}, {key: 'max_reply', text: '最大回复'}, {key: 'max_us', text: '最慢耗时'}]);
        ctrl.visits = x => x ? x.reads + x.writes : 0;
        ctrl.share = x => ctrl.visits(x) ? Format.percent(100 * x.busiest_visits / ctrl.visits(x)) : '—';
        ctrl.size = Format.bytes;
        ctrl.time = t => t ? Format.time(t) : '—';
        const get = (x, field) => field === 'bytes' ? x.input + x.output : field === 'visits' ? ctrl.visits(x) : x[field];
        ctrl.filter = () => {
            const query = (ctrl.query || '').toLowerCase();
            ctrl.keys = (ctrl.v?.keys || []).filter(k =>
                (ctrl.db == null || k.db === ctrl.db) && (ctrl.slot == null || k.slot === ctrl.slot) &&
                (ctrl.group == null || k.group === ctrl.group) &&
                [k.owner.user, k.owner.command, k.id].some(x => x.toLowerCase().includes(query))
            ).sort((a, b) => get(b, ctrl.order) - get(a, ctrl.order));
        };
        ctrl.draw = () => {
            ctrl.filter();
            const slots = ctrl.v?.slots || [];
            const canvas = $element[0].querySelector('canvas');
            if (!canvas || !slots.length) { return; }
            const ctx = canvas.getContext('2d');
            const max = Math.max(0, ...slots.map(x => get(x, ctrl.metric)));
            ctrl.maxLabel = ctrl.metric === 'bytes' ? ctrl.size(max) : Format.number(max);
            ctx.clearRect(0, 0, canvas.width, canvas.height);
            slots.forEach(x => {
                const left = 16 * (x.id % 64);
                const top = 16 * Math.floor(x.id / 64);
                const value = get(x, ctrl.metric);
                const level = value && max ? Math.ceil(8 * Math.sqrt(value / max)) : 0;
                ctx.fillStyle = tones[level];
                ctx.fillRect(left + 1, top + 1, 14, 14);
                if (x.id === ctrl.slot) {
                    ctx.strokeStyle = '#121d47';
                    ctx.lineWidth = 3;
                    ctx.strokeRect(left + 1.5, top + 1.5, 13, 13);
                }
            });
            ctrl.focus = slots[ctrl.slot] || slots.find(x => get(x, ctrl.metric) === max);
        };
        const at = e => {
            const rect = e.currentTarget.getBoundingClientRect();
            const column = Math.max(0, Math.min(63, Math.floor((e.clientX - rect.left) * 64 / rect.width)));
            const row = Math.max(0, Math.min(15, Math.floor((e.clientY - rect.top) * 16 / rect.height)));
            return row * 64 + column;
        };
        ctrl.hover = e => { ctrl.focus = ctrl.v.slots[at(e)]; };
        ctrl.select = id => { ctrl.slot = id; ctrl.draw(); };
        ctrl.pick = e => ctrl.select(ctrl.slot === at(e) ? null : at(e));
        ctrl.move = e => {
            const steps = {ArrowUp: -64, ArrowDown: 64, ArrowLeft: -1, ArrowRight: 1};
            if (e.key === 'Escape') { ctrl.select(null); }
            if (!steps[e.key]) { return; }
            e.preventDefault();
            ctrl.select(Math.max(0, Math.min(1023, (ctrl.slot ?? ctrl.focus?.id ?? 0) + steps[e.key])));
        };
        ctrl.reset = () => {
            ctrl.db = ctrl.group = ctrl.slot = null;
            ctrl.query = '';
            ctrl.draw();
        };
        ctrl.nodeStatus = n => n.stale_ms && ctrl.now > n.stale_ms && n.top_k ? '快照过期' : ctrl.status[n.status];
        ctrl.memoryState = {waiting:'等待访问', checking:'探测中', expired:'等待超时', stale:'拓扑或授权已变化', missing:'键已不存在',
            request_error:'业务请求失败', unavailable:'节点不可用', db_unavailable:'DB 不可用', unsupported_or_denied:'读取失败或无权限'};
        ctrl.inspect = k => {
            if (ctrl.busy || ctrl.stale || !ctrl.v.comparable || !k.source_token) return;
            const id = ticket;
            ctrl.busy = true;
            schedule.cancel(timer);
            const u = {confirm:true, token:k.source_token, db:k.db, slot:k.slot, id:k.id, capture_id:ctrl.v.capture_id};
            Confirm.open({
                title: '确认候选键内存？', message: '目标 Proxy 下次命中时将向主库发起一次 MEMORY USAGE 抽样检查。结果是内存估算，不代表回复长度。',
                details: ['DB ' + k.db + ' · Group ' + k.group + ' · slot ' + k.slot, '指纹 ' + k.id], confirmText:'开始检查'
            }).then(() => {
                if (id !== ticket) return;
                return Api.request('PUT', ctrl.product, '/api/topom/diagnostics/traffic/memory/{xauth}', u).then(() => {
                    if (id === ticket) { ctrl.busy = false; return ctrl.load(); }
                }).catch(e => { if (id === ticket) ctrl.error = Api.errorMessage(e); });
            }, angular.noop).finally(() => {
                if (id === ticket) { ctrl.busy = false; ctrl.schedule(); }
            });
        };
        ctrl.schedule = () => {
            schedule.cancel(timer);
            timer = schedule(() => {
                ctrl.now = Date.now();
                ctrl.stale = ctrl.now - ctrl.v?.at_ms > 15000;
                if ((ctrl.live || ctrl.checking && ctrl.now < ctrl.checkUntil) && !ctrl.busy) { ctrl.load(); }
                else { ctrl.schedule(); }
            }, 5000);
        };
        ctrl.load = policy => {
            if (!ctrl.product || ctrl.busy) { return; }
            const id = ++ticket;
            const product = ctrl.product;
            const path = '/api/topom/diagnostics/traffic/{xauth}?window=' + ctrl.window;
            ctrl.busy = true;
            ctrl.error = '';
            schedule.cancel(timer);
            const read = () => Api.request('GET', product, path);
            const request = policy ? Api.request('PUT', product, path, angular.copy(policy)).then(read) : read();
            return request.then(data => {
                if (id !== ticket) { return; }
                ctrl.v = data;
                const pending = (data.proxies || []).filter(p => ['waiting', 'checking'].includes(p.memory?.status));
                ctrl.checking = pending.length > 0;
                ctrl.checkUntil = Math.max(0, ...pending.map(p => p.memory.deadline_ms + 6000));
                ctrl.now = Date.now();
                ctrl.stale = ctrl.now - data.at_ms > 15000;
                ctrl.nodeKeys = (data.nodes || []).flatMap(node => (node.keys || []).map(row => ({node, ...row})));
                if (policy) { ctrl.reset(); } else { ctrl.draw(); }
            }).catch(error => {
                if (id === ticket) { ctrl.error = '请刷新核对当前采集状态。' + Api.errorMessage(error); }
            }).finally(() => {
                if (id === ticket) { ctrl.busy = false; ctrl.schedule(); }
            });
        };
        ctrl.$onChanges = () => {
            ticket++;
            ctrl.policy = {sample_every: 100, seconds: 300};
            ctrl.window = '60';
            ctrl.checking = false;
            ctrl.large = 'large_requests';
            ctrl.metric = ctrl.order = 'visits';
            ctrl.v = ctrl.focus = null;
            ctrl.busy = ctrl.live = false;
            ctrl.reset();
            ctrl.load();
        };
        $scope.$on('cluster:refreshRequested', (e, p) => { if (p?.product === ctrl.product) { ctrl.load(); } });
        ctrl.$onDestroy = () => { ticket++; schedule.cancel(timer); };
    }]
});

'use strict';

consoleApp.component('sessionsPanel', {
    bindings: {product: '<'},
    template: `
        <div class="diag-stack" aria-label="客户端会话">
            <section class="card">
                <header class="card-header"><div><h2 class="card-title">客户端会话</h2>
                    <p>按节点分页。连接变化时，下一页可能包含重复项或遗漏项。</p></div>
                    <label><input type="checkbox" ng-model="$ctrl.live" ng-disabled="$ctrl.selected.length || $ctrl.busy" ng-change="$ctrl.schedule()"> 每 5 秒刷新</label>
                    <button class="button button-secondary" ng-click="$ctrl.load($ctrl.page)" ng-disabled="$ctrl.busy">刷新会话</button>
                </header>
                <form class="diag-controls" name="filters" ng-submit="filters.$valid && $ctrl.search()">
                    <label class="form-label">Proxy<select class="form-control" ng-model="$ctrl.draft.target">
                        <option value="">全部节点</option>
                        <option ng-repeat="p in $ctrl.nodes" ng-value="p.token">{{p.address}}</option>
                    </select></label>
                    <label class="form-label">来源 IP<input class="form-control" ng-model="$ctrl.draft.ip" placeholder="精确地址"></label>
                    <label class="form-label">账号<input class="form-control" ng-model="$ctrl.draft.user" maxlength="256"></label>
                    <label class="form-label">DB<input class="form-control" type="number" min="0" ng-model="$ctrl.draft.db"></label>
                    <label class="form-label">最后命令<input class="form-control" ng-model="$ctrl.draft.command"></label>
                    <label class="form-label">最短空闲（秒）<input class="form-control" type="number" min="0" ng-model="$ctrl.draft.idle"></label>
                    <label class="form-label">分组<select class="form-control" ng-model="$ctrl.draft.group">
                        <option value="ip">来源 IP</option><option value="user">账号</option>
                        <option value="db">DB</option><option value="command">最后命令</option>
                    </select></label>
                    <label class="form-label">排名<select class="form-control" ng-model="$ctrl.draft.sort">
                        <option value="">连接 ID</option><option value="qps">QPS</option><option value="bytes">累计流量</option><option value="pending">积压请求</option>
                    </select></label>
                    <button class="button button-primary" ng-disabled="$ctrl.busy || filters.$invalid">筛选会话</button>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.reset()" ng-disabled="$ctrl.busy">重置</button>
                </form>
                <details class="diag-details"><summary>建连提示与来源备注</summary>
                    <div class="diag-controls">
                        <label class="form-label">建连提醒阈值（次/秒）<input type="number" class="form-control" min="1" ng-model="$ctrl.threshold" placeholder="未设置"></label>
                        <label class="form-label">来源 IP<input class="form-control" ng-model="$ctrl.aliasIP" maxlength="64"></label>
                        <label class="form-label">业务备注<input class="form-control" ng-model="$ctrl.alias" maxlength="64" placeholder="留空移除"></label>
                        <button class="button button-secondary" ng-click="$ctrl.save()" ng-disabled="!$ctrl.aliasIP">保存本机备注</button>
                    </div>
                    <p class="form-hint">备注只保存在本浏览器，按集群隔离。新建连接按节点统计全部来源，包含已断开连接。</p>
                </details>
                <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
                <div class="diag-outcomes" ng-if="$ctrl.proxies">
                    <span>响应节点 <b>{{$ctrl.ready}} / {{$ctrl.proxies.length}}</b></span>
                    <span>已知连接 <b>{{$ctrl.total | number}}</b></span><span>符合条件 <b>{{$ctrl.matched | number}}</b></span>
                    <span>第 {{$ctrl.page}} 页，每节点 {{$ctrl.size}} 条</span>
                    <button class="button button-secondary" ng-click="$ctrl.load($ctrl.page-1)" ng-disabled="$ctrl.busy || $ctrl.page<=1">上一页</button>
                    <button class="button button-secondary" ng-click="$ctrl.load($ctrl.page+1)" ng-disabled="$ctrl.busy || !$ctrl.more">下一页</button>
                </div>
                <div class="diag-controls" ng-if="$ctrl.selected.length">
                    <button type="button" class="button button-danger" ng-click="$ctrl.closeSelected()" ng-disabled="$ctrl.busy">终止已选连接（{{$ctrl.selected.length}}）</button>
                    <span>最多选择 128 条。已暂停自动刷新，翻页或刷新将清空选择。</span>
                </div>
                <details class="diag-details" ng-if="$ctrl.results.length" open>
                    <summary>终止结果 · 已请求 {{$ctrl.accepted}} / {{$ctrl.results.length}}，请刷新核实</summary>
                    <div ng-repeat="x in $ctrl.results">{{x.node}} #{{x.id}} · {{x.label}}</div>
                </details>
            </section>
            <section class="card" ng-repeat="p in $ctrl.proxies track by p.token">
                <header class="card-header"><h2 class="card-title">{{p.address}}</h2>
                    <span ng-if="p.status==='ready'">{{p.matched}} / {{p.total}} 个连接</span>
                </header>
                <p ng-if="p.status!=='ready'" class="inline-alert inline-alert--warning">无法查询该节点，请检查连接或 Proxy 版本。</p>
                <div ng-if="p.status==='ready'">
                    <div class="diag-outcomes">
                        <span ng-class="{'inline-alert--warning': $ctrl.threshold && p.new_connections >= 10 * $ctrl.threshold}">
                            近 10 秒新建 <b>{{p.new_connections / 10 | number:1}} 次/秒</b>
                            <strong ng-if="$ctrl.threshold && p.new_connections >= 10 * $ctrl.threshold">建连速率过高</strong>
                        </span>
                        <span ng-repeat="s in p.sources | limitTo:5">{{s.ip}} 新建 {{s.count}}</span>
                    </div>
                    <details ng-if="p.dedicated" class="diag-details">
                        <summary>独享后端连接 · {{p.dedicated.active}} / {{p.dedicated.limit}} · 本页匹配 {{p.dedicated.matched}}</summary>
                        <div class="diag-outcomes">
                            <span>单账号上限 {{p.dedicated.per_user}}</span><span>单后端上限 {{p.dedicated.per_node}}</span>
                            <span>空闲回收 {{p.dedicated.idle_seconds}} 秒</span><span>累计建立 {{p.dedicated.created | number}}</span>
                            <span>超额拒绝 {{p.dedicated.rejected | number}}</span><span>空闲回收次数 {{p.dedicated.expired | number}}</span>
                            <span>主动中断 {{p.dedicated.invalidated | number}}</span><span>异常关闭 {{p.dedicated.failed | number}}</span>
                        </div>
                        <p class="form-hint">配额和累计次数按当前 Proxy 进程统计。明细只展示当前页会话占用的前 128 条，账号和后端用量包含其他会话。</p>
                        <div class="diag-scroll" ng-if="p.dedicated.rows.length"><table class="diag-table" aria-label="独享连接明细">
                            <thead><tr><th>会话 ID</th><th>用途</th><th>状态</th><th>账号</th><th>账号占用</th><th>DB</th><th>后端</th><th>后端占用</th><th>连接时长（秒）</th><th>距上次活动（秒）</th></tr></thead>
                            <tbody><tr ng-repeat="d in p.dedicated.rows">
                                <td>{{d.session}}</td><td>{{$ctrl.purposes[d.purpose] || d.purpose}}</td>
                                <td>{{$ctrl.states[d.state] || d.state}}</td><td>{{d.user}}</td><td>{{d.user_count}}</td><td>{{d.db}}</td>
                                <td>{{d.address}}</td><td>{{d.node_count}}</td><td>{{d.age}}</td><td>{{d.idle}}</td>
                            </tr></tbody>
                        </table></div>
                    </details>
                    <details class="diag-details"><summary>匹配连接分组 · 前 20 项</summary>
                        <div class="diag-scroll"><table class="diag-table" aria-label="连接分组">
                            <thead><tr><th>分组</th><th>连接数</th><th>QPS</th><th>累计输入</th><th>累计输出</th><th>积压</th></tr></thead>
                            <tbody><tr ng-repeat="g in p.groups"><td>{{g.label || '未认证'}}</td><td>{{g.count}}</td>
                            <td>{{g.qps}}</td><td>{{$ctrl.bytes(g.input)}}</td><td>{{$ctrl.bytes(g.output)}}</td><td>{{g.pending}}</td></tr></tbody>
                        </table></div>
                    </details>
                    <p ng-if="!p.rows.length" class="form-hint">本页无匹配连接。</p>
                    <div ng-if="p.rows.length" class="diag-scroll"><table class="diag-table" aria-label="会话明细">
                        <thead><tr><th ng-if="p.can_close">选择</th><th>ID</th><th>客户端</th><th>名称 / 客户端库</th><th>账号</th><th>DB</th><th>最后命令</th><th>累计请求</th><th>QPS</th><th>输入 / 输出</th><th>积压</th><th>连接时长（秒）</th><th>空闲（秒）</th></tr></thead>
                        <tbody><tr ng-repeat="r in p.rows track by r.id">
                            <td ng-if="p.can_close"><input type="checkbox" ng-model="r.picked" ng-change="$ctrl.select()" aria-label="选择 {{p.address}} 连接 {{r.id}}"
                                ng-disabled="$ctrl.busy || (!r.picked && $ctrl.selected.length>=128)"></td>
                            <td>{{r.id}}</td><td>{{r.address}} <small>{{$ctrl.aliases[r.ip]}}</small></td><td>{{r.name || "—"}} <small>{{r.library}} {{r.version}}</small></td><td>{{r.user || '未认证'}}</td><td>{{r.db}}</td>
                            <td>{{r.command}}</td><td>{{r.requests | number}}</td><td>{{r.qps}}</td><td>{{$ctrl.bytes(r.input)}} / {{$ctrl.bytes(r.output)}}</td>
                            <td>{{r.pending}}</td><td>{{r.age}}</td><td>{{r.idle}}</td>
                        </tr></tbody>
                    </table></div>
                </div>
            </section>
        </div>`,
    controller: ['Api', 'Format', 'VisibleTimeout', 'Preferences', 'Confirm', function (Api, Format, schedule, Preferences, Confirm) {
        const ctrl = this;
        let epoch = 0;
        let timer;
        ctrl.purposes = {authorization: '权限校验', cross_slot: '跨 slot 查询', blocking: '阻塞命令', pubsub: '频道订阅', pubsub_query: '频道查询', transaction: '事务', function_query: '函数查询'};
        ctrl.states = {connecting: '建立中', ready: '已连接', waiting: '阻塞等待'};
        ctrl.size = 40;
        ctrl.bytes = Format.bytes;
        ctrl.schedule = () => {
            schedule.cancel(timer);
            if (ctrl.live) timer = schedule(() => { if (!ctrl.busy) ctrl.load(ctrl.page); else ctrl.schedule(); }, 5000);
        };
        ctrl.save = () => {
            if (!/^[0-9a-fA-F:.]+$/.test(ctrl.aliasIP)) return;
            if (!ctrl.alias) delete ctrl.aliases[ctrl.aliasIP];
            else ctrl.aliases[ctrl.aliasIP] = ctrl.alias;
            Preferences.set('sessions.' + ctrl.product, ctrl.aliases);
            ctrl.alias = ctrl.aliasIP = '';
        };
        ctrl.select = () => {
            ctrl.live = false;
            ctrl.schedule();
            ctrl.selected = ctrl.proxies.filter(p => p.can_close).flatMap(p => p.rows.filter(r => r.picked)
                .map(({id, address, user, db}) => ({token: p.token, boot: p.boot, id, address, user, db})));
        };
        ctrl.closeSelected = () => {
            if (ctrl.busy || !ctrl.selected.length || ctrl.selected.length > 128) return;
            const targets = ctrl.selected.slice();
            const current = epoch;
            const nodes = new Map(ctrl.proxies.map(p => [p.token, p.address]));
            ctrl.busy = true;
            Confirm.open({
                title: '终止 ' + targets.length + ' 条连接？',
                message: '客户端可能重连。已发送到后端的写入仍可能成功，操作无法撤回。',
                details: targets.map(x => nodes.get(x.token) + ' #' + x.id + ' · ' + x.address + ' · ' + (x.user || '未认证') + ' · DB ' + x.db),
                confirmText: '确认终止', danger: true
            }).then(() => {
                if (current !== epoch) return;
                ctrl.results = [];
                const labels = {requested: '已请求终止', stale: '连接已变更或已断开', disabled: '节点未启用', unconfirmed: '结果未知'};
                return Api.request('PUT', ctrl.product, '/api/topom/diagnostics/sessions/close/{xauth}', {confirm: true, targets}).then(rows => {
                    if (current !== epoch) return;
                    ctrl.results = rows.map(x => ({...x, node: nodes.get(x.token), label: labels[x.status] || labels.unconfirmed}));
                    ctrl.accepted = rows.filter(x => x.status === 'requested').length;
                    return ctrl.load(ctrl.page);
                }).catch(err => {
                    if (current === epoch) ctrl.error = Api.errorMessage(err) + '。请先刷新核实连接状态。';
                });
            }, angular.noop).finally(() => { if (current === epoch) ctrl.busy = false; });
        };
        ctrl.load = (page = 1) => {
            ctrl.selected = [];
            const id = ++epoch;
            ctrl.busy = true;
            ctrl.error = '';
            const query = new URLSearchParams({page, size: ctrl.size});
            for (const [key, value] of Object.entries(ctrl.filters)) {
                if (value != null && value !== '') query.set(key, value);
            }
            return Api.request('GET', ctrl.product, '/api/topom/diagnostics/sessions/{xauth}?' + query).then(data => {
                if (id !== epoch) return;
                ctrl.proxies = data;
                if (!ctrl.filters.target) ctrl.nodes = data;
                const known = data.filter(p => p.status === 'ready');
                ctrl.ready = known.length;
                ctrl.total = known.reduce((sum, p) => sum + p.total, 0);
                ctrl.matched = known.reduce((sum, p) => sum + p.matched, 0);
                ctrl.page = page;
                ctrl.more = known.some(p => p.matched > ctrl.size * page);
            }).catch(err => {
                if (id !== epoch) return;
                ctrl.proxies = null;
                ctrl.error = Api.errorMessage(err);
            }).finally(() => { if (id === epoch) { ctrl.busy = false; ctrl.schedule(); } });
        };
        ctrl.search = () => { ctrl.filters = {...ctrl.draft}; return ctrl.load(); };
        ctrl.reset = () => { ctrl.draft = {group: 'ip'}; return ctrl.search(); };
        ctrl.$onChanges = () => {
            ctrl.live = false;
            ctrl.results = [];
            ctrl.alias = ctrl.aliasIP = '';
            ctrl.aliases = Preferences.get('sessions.' + ctrl.product, {});
            ctrl.proxies = ctrl.nodes = null; ctrl.reset(); };
        ctrl.$onDestroy = () => { epoch++; schedule.cancel(timer); };
    }]
});

'use strict';

dashboard.component('sessionsPanel', {
    bindings: {product: '<'},
    template: `
        <div class="diag-stack" aria-label="客户端会话">
            <section class="card">
                <header class="card-header"><div><h2 class="card-title">客户端会话</h2>
                    <p>按节点分页。连接变化时，下一页可能包含重复项或遗漏项。</p></div>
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
                    <label class="form-label">连接数排名<select class="form-control" ng-model="$ctrl.draft.group">
                        <option value="ip">来源 IP</option><option value="user">账号</option>
                        <option value="db">DB</option><option value="command">最后命令</option>
                    </select></label>
                    <button class="button button-primary" ng-disabled="$ctrl.busy || filters.$invalid">筛选会话</button>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.reset()" ng-disabled="$ctrl.busy">重置</button>
                </form>
                <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
                <div class="diag-outcomes" ng-if="$ctrl.proxies">
                    <span>响应节点 <b>{{$ctrl.ready}} / {{$ctrl.proxies.length}}</b></span>
                    <span>已知连接 <b>{{$ctrl.total | number}}</b></span><span>符合条件 <b>{{$ctrl.matched | number}}</b></span>
                    <span>第 {{$ctrl.page}} 页，每节点 {{$ctrl.size}} 条</span>
                    <button class="button button-secondary" ng-click="$ctrl.load($ctrl.page-1)" ng-disabled="$ctrl.busy || $ctrl.page<=1">上一页</button>
                    <button class="button button-secondary" ng-click="$ctrl.load($ctrl.page+1)" ng-disabled="$ctrl.busy || !$ctrl.more">下一页</button>
                </div>
            </section>
            <section class="card" ng-repeat="p in $ctrl.proxies track by p.token">
                <header class="card-header"><h2 class="card-title">{{p.address}}</h2>
                    <span ng-if="p.status==='ready'">{{p.matched}} / {{p.total}} 个连接</span>
                </header>
                <p ng-if="p.status!=='ready'" class="inline-alert inline-alert--warning">无法查询该节点，请检查连接或 Proxy 版本。</p>
                <div ng-if="p.status==='ready'">
                    <div class="diag-outcomes"><span ng-repeat="g in p.groups">{{g.label || '未认证'}} <b>{{g.count}}</b></span></div>
                    <p ng-if="!p.rows.length" class="form-hint">本页无匹配连接。</p>
                    <div ng-if="p.rows.length" class="diag-scroll"><table class="diag-table" aria-label="会话明细">
                        <thead><tr><th>ID</th><th>客户端</th><th>账号</th><th>DB</th><th>最后命令</th><th>累计请求</th><th>连接时长（秒）</th><th>空闲（秒）</th></tr></thead>
                        <tbody><tr ng-repeat="r in p.rows track by r.id">
                            <td>{{r.id}}</td><td>{{r.address}}</td><td>{{r.user || '未认证'}}</td><td>{{r.db}}</td>
                            <td>{{r.command}}</td><td>{{r.requests | number}}</td><td>{{r.age}}</td><td>{{r.idle}}</td>
                        </tr></tbody>
                    </table></div>
                </div>
            </section>
        </div>`,
    controller: ['Api', function (Api) {
        const ctrl = this;
        let epoch = 0;
        ctrl.size = 40;
        ctrl.load = (page = 1) => {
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
            }).finally(() => { if (id === epoch) ctrl.busy = false; });
        };
        ctrl.search = () => { ctrl.filters = {...ctrl.draft}; return ctrl.load(); };
        ctrl.reset = () => { ctrl.draft = {group: 'ip'}; return ctrl.search(); };
        ctrl.$onChanges = () => { ctrl.proxies = ctrl.nodes = null; ctrl.reset(); };
        ctrl.$onDestroy = () => { epoch++; };
    }]
});

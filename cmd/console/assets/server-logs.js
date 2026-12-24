'use strict';

consoleApp.component('serverLogsPanel', {
    bindings: {product: '<'},
    template: `
        <div class="diag-stack" aria-label="Server 日志">
            <section class="card">
                <header class="card-header"><div><h2 class="card-title">Server 命令日志</h2>
                    <p>按需读取各节点最近的记录，过滤后合并。慢日志只统计后端执行时间。只显示命令名和参数项数。</p></div>
                </header>
                <form name="logs" class="diag-controls" ng-submit="logs.$valid && $ctrl.load()">
                    <label class="form-label">记录类型<select class="form-control" ng-model="$ctrl.draft.kind">
                        <option value="slow">慢命令</option><option value="large-request">大请求</option><option value="large-reply">大回复</option>
                    </select></label>
                    <label class="form-label">节点角色<select class="form-control" ng-model="$ctrl.draft.role">
                        <option value="">全部</option><option value="primary">主节点</option><option value="replica">副本</option>
                    </select></label>
                    <label class="form-label">Group<input class="form-control" type="number" min="1" max="9999" ng-model="$ctrl.draft.group"></label>
                    <label class="form-label">命令<input class="form-control" maxlength="64" ng-model="$ctrl.draft.command" placeholder="GET"></label>
                    <label class="form-label">最小值（{{$ctrl.draft.kind==='slow' ? '微秒' : '字节'}}）<input type="number" min="0" class="form-control" ng-model="$ctrl.draft.minimum"></label>
                    <label class="form-label">起始时间<input class="form-control" type="datetime-local" ng-model="$ctrl.since"></label>
                    <label class="form-label">记录上限<input class="form-control" type="number" min="1" max="100" required ng-model="$ctrl.draft.limit"></label>
                    <label class="form-label">排序方式<select class="form-control" ng-model="$ctrl.draft.order">
                        <option value="time">最新优先</option><option value="value">最大优先</option>
                    </select></label>
                    <button class="button button-primary" ng-disabled="logs.$invalid || $ctrl.busy">查询日志</button>
                </form>
                <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
                <div class="diag-outcomes" ng-if="$ctrl.view">
                    <span>读取成功 {{$ctrl.view.responded}} / {{$ctrl.view.nodes.length}} 个节点</span>
                    <span>命中 {{$ctrl.view.matched}} 条，展示 {{$ctrl.view.rows.length}} 条</span>
                    <span>查询于 {{$ctrl.view.at * 1000 | date:'HH:mm:ss'}}</span>
                    <strong ng-if="$ctrl.view.responded!==$ctrl.view.nodes.length">部分节点读取失败，请查看节点状态。</strong>
                </div>
            </section>
            <section class="card" ng-if="$ctrl.view">
                <h2 class="card-title">{{$ctrl.names[$ctrl.view.kind]}}记录</h2>
                <p class="form-hint" ng-if="!$ctrl.view.rows.length">当前查询范围内没有匹配记录。请核对节点权限、采集配置和筛选条件。</p>
                <div class="diag-scroll" ng-if="$ctrl.view.rows.length">
                    <table class="diag-table" aria-label="后端日志明细">
                        <thead><tr><th>时间</th><th>Group</th><th>节点</th><th>角色</th><th>记录 ID</th><th>命令</th><th>含命令的项数</th><th>{{$ctrl.view.kind==='slow' ? '执行时间（微秒）' : '大小（字节）'}}</th></tr></thead>
                        <tbody><tr ng-repeat="r in $ctrl.view.rows">
                            <td>{{r.at * 1000 | date:'yyyy-MM-dd HH:mm:ss'}}</td><td>{{r.group}}</td><td>{{r.address}}</td>
                            <td>{{r.role==='primary' ? '主节点' : '副本'}}</td><td>{{r.id}}</td><td>{{r.command}}</td><td>{{r.argc}}</td><td>{{r.value | number}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <details class="diag-details" ng-open="$ctrl.view.responded!==$ctrl.view.nodes.length">
                    <summary>节点状态</summary>
                    <div class="diag-scroll"><table class="diag-table" aria-label="日志节点状态">
                        <thead><tr><th>节点</th><th>Group</th><th>来源</th><th>读取</th><th>异常格式</th><th>命中</th><th>状态</th></tr></thead>
                        <tbody><tr ng-repeat="p in $ctrl.view.nodes">
                            <td>{{p.address}}</td><td>{{p.group}}</td><td>{{p.source || '—'}}</td><td>{{p.scanned}}</td><td>{{p.invalid}}</td><td>{{p.matched}}</td><td>{{$ctrl.states[p.status] || '不可用'}}</td>
                        </tr></tbody>
                    </table></div>
                </details>
            </section>
        </div>`,
    controller: ['Api', function (Api) {
        const c = this;
        let epoch = 0;
        c.names = {slow:'慢命令', 'large-request':'大请求', 'large-reply':'大回复'};
        c.states = {ok:'正常', empty:'无记录', unsupported:'不支持', denied:'无权限', timeout:'超时', malformed:'格式异常'};
        c.load = () => {
            const id = ++epoch;
            c.error = '';
            c.busy = true;
            const q = new URLSearchParams();
            for (const [k, v] of Object.entries(c.draft)) if (v != null && v !== '') q.set(k, v);
            if (c.since) q.set('since', Math.floor(c.since.getTime()/1000));
            return Api.request('GET', c.product, '/api/topom/diagnostics/server-logs/{xauth}?' + q).then(v => {
                if (epoch === id) c.view = v;
            }).catch(e => {
                if (epoch === id) { c.view = null; c.error = Api.errorMessage(e); }
            }).finally(() => { if (epoch === id) c.busy = false; });
        };
        c.$onChanges = () => {
            c.view = c.since = null;
            c.draft = {kind:'slow', order:'time', role:'', limit:50};
            c.load();
        };
        c.$onDestroy = () => { epoch++; };
    }]
});

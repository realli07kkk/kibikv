'use strict';

consoleApp.component('requestTrace', {
    bindings:{product:'<'},
    template:`
    <div class="diag-stack">
        <section class="card">
            <header class="card-header">
                <div><h2 class="card-title">实时请求追踪</h2>
                    <p>至少填写一个条件。各条件同时满足才记录，多键请求按第一个匹配的键展示。仅保留指纹和请求摘要。</p>
                </div>
                <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy">刷新记录</button>
            </header>
            <div ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</div>
            <form name="form" ng-submit="form.$valid && $ctrl.start()">
                <div class="diag-controls">
                    <label class="form-label">追踪节点<select class="form-control" ng-model="$ctrl.token" ng-options="p.token as p.address for p in $ctrl.view.proxies"><option value="">全部已注册 Proxy</option></select></label>
                    <label class="form-label">采样分母<input type="number" required min="1" max="1000000" class="form-control" ng-model="$ctrl.draft.sample_every"></label>
                    <label class="form-label">采集秒数<input type="number" required min="10" max="3600" class="form-control" ng-model="$ctrl.draft.seconds"></label>
                </div>
                <div class="diag-controls">
                    <label class="form-label">来源 IP / CIDR<input class="form-control" ng-model="$ctrl.match.source"></label>
                    <label class="form-label">客户端 ID<input class="form-control" type="number" min="1" max="9007199254740991" ng-model="$ctrl.draft.client_id"></label>
                    <label class="form-label">账号<input class="form-control" ng-model="$ctrl.match.user"></label>
                    <label class="form-label">DB<input class="form-control" type="number" min="0" ng-model="$ctrl.match.db"></label>
                    <label class="form-label">命令<input class="form-control" ng-model="$ctrl.match.command" placeholder="MGET"></label>
                    <label class="form-label">读写类型<select class="form-control" ng-model="$ctrl.match.access">
                        <option value="">不限</option><option value="read">读</option><option value="write">写</option>
                    </select></label>
                </div>
                <div class="diag-controls">
                    <label class="form-label">Key 匹配<select class="form-control" ng-model="$ctrl.match.key_type">
                        <option value="exact">精确</option><option value="prefix">前缀</option><option value="glob">单个 * 通配</option>
                    </select></label>
                    <label class="form-label">Key<input class="form-control" type="password" autocomplete="new-password" ng-model="$ctrl.match.key" ng-trim="false"></label>
                    <label><input type="checkbox" ng-model="$ctrl.match.key_base64"> Base64</label>
                    <label class="form-label">slot<input class="form-control" type="number" min="0" max="1023" ng-model="$ctrl.match.slot"></label>
                    <label class="form-label">Group<input class="form-control" type="number" min="1" max="9999" ng-model="$ctrl.match.group"></label>
                </div>
                <div class="diag-controls">
                    <label class="form-label">最小总耗时 (µs)<input class="form-control" type="number" min="1" ng-model="$ctrl.draft.min_us"></label>
                    <label class="form-label">最小请求 (B)<input class="form-control" type="number" min="1" ng-model="$ctrl.draft.min_input"></label>
                    <label class="form-label">最小回复 (B)<input class="form-control" type="number" min="1" ng-model="$ctrl.draft.min_output"></label>
                    <label><input type="checkbox" ng-model="$ctrl.draft.errors_only"> 仅错误</label>
                    <button class="button button-primary" ng-disabled="form.$invalid || $ctrl.busy">开始追踪</button>
                    <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy || !$ctrl.view" ng-click="$ctrl.stop()">停止并清空</button>
                </div>
            </form>
        </section>
        <section class="card" ng-if="$ctrl.view">
            <header class="card-header"><div><h2 class="card-title">追踪中 {{$ctrl.view.active}} / {{$ctrl.view.proxies.length || 0}} 个节点</h2>
                <p>响应 {{$ctrl.view.responded}} 个 · {{$ctrl.date($ctrl.view.at)}} 更新</p></div>
                <label><input type="checkbox" ng-model="$ctrl.auto"> 每 3 秒刷新</label></header>
            <p class="inline-alert inline-alert--warning" ng-if="!$ctrl.view.comparable && ($ctrl.view.active || $ctrl.view.records.length || $ctrl.view.responded!==$ctrl.view.proxies.length)">
                覆盖不完整、采集批次不同、已到期或有丢样，不能按集群全量解读。汇总截断 {{$ctrl.view.truncated || 0}} 条。</p>
            <div class="diag-scroll"><table class="diag-table" aria-label="追踪节点">
                <thead><tr><th>地址 / 状态</th><th>批次</th><th>采样</th><th>已选 / 留存过</th><th>丢弃 / 覆盖</th><th>到期</th></tr></thead>
                <tbody><tr ng-repeat="p in $ctrl.view.proxies track by p.token">
                    <td>{{p.address}} · {{$ctrl.status[p.status]}} {{p.topology_changed ? '· 拓扑变更' : ''}}</td><td>{{p.capture_id | limitTo:10}}</td>
                    <td>{{p.sample_every ? '1/' + p.sample_every : '—'}}</td><td>{{p.selected}} / {{p.accepted}}</td>
                    <td>{{p.dropped}} / {{p.overwritten}}</td><td>{{$ctrl.date(p.expires_at)}}</td>
                </tr></tbody></table></div>
        </section>
        <section class="card">
            <header class="card-header"><div><h2 class="card-title">最近记录</h2><p>最多 256 条。阶段用时取最后完成的后端分支，单位为 µs。</p></div>
                <input class="form-control" type="search" placeholder="筛选当前结果" aria-label="筛选追踪结果" ng-model="$ctrl.query"></header>
            <p ng-if="!$ctrl.view.records.length" class="form-hint">暂无符合条件的请求。</p>
            <div class="diag-scroll" ng-if="$ctrl.view.records.length"><table class="diag-table" aria-label="请求追踪记录">
                <thead><tr><th>时间 / 节点 / 批次</th><th>账号 / 会话 / 来源指纹</th><th>命令 / DB</th><th>Key 指纹 / slot / 组</th><th>请求 / 回复 (B)</th><th>结果</th><th>总耗时 / 分支</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.view.records | filter:$ctrl.query">
                    <td>{{$ctrl.date(r.at_ms)}}<br>{{r.proxy}} · {{r.capture_id | limitTo:10}}</td>
                    <td>{{r.user}} · #{{r.client_id}}<br>{{r.source_id | limitTo:12}}</td>
                    <td>{{r.command}} / {{r.db}}</td>
                    <td title="{{r.key_id}}">{{r.key_id | limitTo:12}} ({{r.key_count}})<br>{{r.key_slot}} / {{r.group || '—'}}</td>
                    <td>{{r.input}} / {{r.output}}</td><td>{{r.outcome}} {{r.error_code}}</td>
                    <td><details><summary>{{r.total_us}} µs · {{r.branches}} 分支</summary>
                        {{r.backend || '本地'}}<br>路由 {{r.route_us}} · 排队 {{r.queue_us}} · 往返 {{r.roundtrip_us}} · 等待 {{r.ordered_wait_us}} · 写回 {{r.write_us}}
                    </details></td>
                </tr></tbody>
            </table></div>
        </section>
    </div>`,
    controller:['Api','Confirm','$interval',function(Api,Confirm,$interval) {
        const c = this;
        let epoch = 0;
        c.status = {active:'采集中',disabled:'已关闭',expired:'已到期',different_capture:'不同批次',timeout:'超时',unavailable:'未确认或版本不支持'};
        c.date = ms => ms ? new Date(ms).toLocaleString() : '—';
        const clean = o => Object.fromEntries(Object.entries(o).filter(([,v])=>v!=null && v!=='' && v!==false));
        c.load = body => {
            const id = ++epoch;
            c.busy = true;
            if (body) c.error='';
            return Api.request(body?'PUT':'GET',c.product,'/api/topom/diagnostics/trace/{xauth}',body).then(v=>{
                if (id!==epoch) return;
                c.view=v;
                if (body) c.auto=body.operation==='start';
            }).catch(e=>{ if (id===epoch) { c.auto=false; c.error=Api.errorMessage(e); } })
                .finally(()=>{ if (id===epoch) c.busy=false; });
        };
        const submit = (op,body) => {
            const id=epoch;
            const node = c.token && c.view.proxies.find(p=>p.token===c.token);
            const start=op==='start';
            if (c.token && !node) { c.error='所选节点已离线。'; return; }
            if (!start && (node || c.view).capture_id) body.capture_id=(node || c.view).capture_id;
            if (node) body.token=c.token;
            body.operation=op;
            c.busy=true;
            Confirm.open({title:start?'开始条件追踪？':'清除追踪记录？',danger:true,confirmText:start?'确认追踪':'确认停止',
                message:(node ? node.address : '全部已注册 Proxy') + (start?' 将替换上一轮采集，匹配条件只在采集期间使用。':' 将停止匹配批次并清空数据。'),
                details:start?{...body,match:{...body.match,key:body.match.key?'••••':undefined}}:body
            }).then(()=>{
                if (id!==epoch) return;
                if (start) c.match.key='';
                c.load(body);
            },()=>{ if (id===epoch) c.busy=false; });
        };
        c.start = () => {
            const match=clean(c.match);
            if (!match.key) { delete match.key_type; delete match.key_base64; }
            const body=clean(c.draft);
            if (!Object.keys(match).length && !body.client_id && !body.min_us && !body.min_input && !body.min_output && !body.errors_only) {
                c.error='请至少填写一个筛选条件。'; return;
            }
            submit('start',{...body,match});
        };
        c.stop = () => submit('stop',{});
        c.$onChanges = () => {
            c.view=c.token=null;
            c.query=c.error='';
            c.auto=false;
            c.draft={sample_every:100,seconds:120};
            c.match={key_type:'exact',access:''};
            c.load();
        };
        const timer=$interval(()=>{ if (c.auto && !c.busy) c.load(); },3000);
        c.$onDestroy=()=>{ epoch++; $interval.cancel(timer); };
    }]
});

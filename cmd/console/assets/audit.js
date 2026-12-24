'use strict';

consoleApp.component('auditPanel', {
    bindings: {product:'<'},
    template: `
    <div class="diag-stack">
        <section class="card">
            <header class="card-header"><div><h2 class="card-title">审计日志</h2>
                <p>管理操作记录变更摘要，业务请求按节点和进程生成键指纹。日志异步写入，排查时请核对覆盖范围和缺口。</p></div>
                <button class="button button-secondary" ng-disabled="$ctrl.busy || !$ctrl.view.records.length" ng-click="$ctrl.export()">导出本页 JSONL</button>
            </header>
            <p role="alert" class="inline-alert inline-alert--error" ng-if="$ctrl.error">{{$ctrl.error}}</p>
            <form name="filter" ng-submit="filter.$valid && $ctrl.load()">
                <div class="diag-controls">
                    <label class="form-label">审计类型<select class="form-control" ng-model="$ctrl.filter.kind">
                        <option value="">全部</option><option value="admin">管理操作</option><option value="request">业务请求</option>
                    </select></label>
                    <label class="form-label">操作或命令<input class="form-control" ng-model="$ctrl.filter.operation" placeholder="SET"></label>
                    <label class="form-label">身份或账号<input class="form-control" ng-model="$ctrl.filter.user"></label>
                    <label class="form-label">来源 IP<input class="form-control" ng-model="$ctrl.filter.ip"></label>
                    <label class="form-label">DB<input class="form-control" type="number" min="0" ng-model="$ctrl.filter.db"></label>
                    <label class="form-label">完整键指纹<input class="form-control" ng-model="$ctrl.filter.key_id"></label>
                    <label class="form-label">结果<select class="form-control" ng-model="$ctrl.filter.outcome">
                        <option value="">全部</option><option ng-repeat="v in $ctrl.outcomes" value="{{v}}">{{v}}</option>
                    </select></label>
                </div>
                <div class="diag-controls">
                    <label class="form-label">开始时间<input class="form-control" type="datetime-local" ng-model="$ctrl.filter.from"></label>
                    <label class="form-label">结束时间<input class="form-control" type="datetime-local" ng-model="$ctrl.filter.to"></label>
                    <label class="form-label">每页条数<input type="number" min="1" max="256" required class="form-control" ng-model="$ctrl.filter.limit"></label>
                    <button class="button button-primary" ng-disabled="$ctrl.busy || filter.$invalid">查询审计</button>
                    <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.reset()">重置</button>
                </div>
            </form>
            <p class="inline-alert inline-alert--warning" ng-if="$ctrl.view.incomplete || $ctrl.loss">部分节点不可用、存储异常或有记录缺口。导出仅包含本页已返回记录。</p>
            <p class="form-hint" ng-if="$ctrl.disabled">部分节点未启用审计。请在相应进程的配置中设置 audit_enabled 和专用持久目录。</p>
            <div class="diag-scroll" ng-if="$ctrl.view.sources.length"><table class="diag-table" aria-label="审计状态">
                <thead><tr><th>来源</th><th>状态</th><th>队列</th><th>已写入</th><th>丢弃 / 存储失败</th><th>临时审计</th></tr></thead>
                <tbody><tr ng-repeat="s in $ctrl.view.sources track by s.token"><td>{{$ctrl.nodeName(s.node)}}</td>
                    <td>{{s.storage_error ? '写入异常' : $ctrl.states[s.state]}}</td>
                    <td>{{s.enabled ? s.queued + ' / ' + s.capacity : '—'}}</td>
                    <td>{{s.enabled ? s.written : '—'}}</td><td>{{s.enabled ? s.dropped + ' / ' + s.failures : '—'}}</td>
                    <td>{{s.expires_at ? '至 ' + $ctrl.date(s.expires_at*1000) : '—'}}</td>
                </tr></tbody>
            </table></div>
        </section>
        <section class="card" ng-if="$ctrl.manage">
            <details class="diag-details"><summary>临时追加业务审计</summary>
                <p class="form-hint">空条件会记录所有已认证的业务命令。先在单节点短时试用，注意磁盘和写入开销。停止仅撤销临时规则。</p>
                <form name="extra" ng-submit="extra.$valid && $ctrl.change(true)">
                    <div class="diag-controls">
                        <label class="form-label">目标 Proxy<select class="form-control" ng-model="$ctrl.target" ng-options="s.token as s.node for s in $ctrl.targets"><option value="">全部可用 Proxy</option></select></label>
                        <label class="form-label">持续秒数<input type="number" required min="10" max="3600" class="form-control" ng-model="$ctrl.seconds"></label>
                        <label class="form-label">限定账号<input class="form-control" ng-model="$ctrl.user"></label>
                        <label class="form-label">键前缀<input type="password" autocomplete="new-password" ng-trim="false" class="form-control" ng-model="$ctrl.prefix"></label>
                        <button class="button button-primary" ng-disabled="extra.$invalid || $ctrl.busy || !$ctrl.targets.length">开启临时审计</button>
                        <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy || !$ctrl.targets.length" ng-click="$ctrl.change(false)">停止临时审计</button>
                    </div>
                </form>
            </details>
            <p ng-if="$ctrl.message" role="status" class="form-hint">{{$ctrl.message}}</p>
        </section>
        <section class="card">
            <header class="card-header"><h2 class="card-title">审计记录 · {{$ctrl.view.records.length || 0}}</h2>
                <button class="button button-secondary" ng-if="$ctrl.view.next" ng-click="$ctrl.load($ctrl.view.next)" ng-disabled="$ctrl.busy">下一页</button>
            </header>
            <p ng-if="!$ctrl.view.records.length" class="form-hint">本次检索没有匹配记录。若有下一页，可继续检索更早的文件。</p>
            <div class="diag-scroll" ng-if="$ctrl.view.records.length"><table class="diag-table" aria-label="审计记录">
                <thead><tr><th>完成时间 / 节点</th><th>身份 / 来源</th><th>操作</th><th>资源或变更</th><th>耗时</th><th>结果</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.view.records track by r.id">
                    <td>{{$ctrl.date(r.at_ms)}}<br>{{$ctrl.nodeName(r.node)}}</td>
                    <td>{{r.user}} · {{r.ip || '—'}}<br><span ng-if="r.client_id">会话 #{{r.client_id}}</span></td>
                    <td>{{r.operation}}<span ng-if="r.kind==='request'"> · DB {{r.db}}</span></td>
                    <td><details ng-if="r.kind==='admin'"><summary>变更摘要</summary><div>操作前 {{r.before || '—'}}</div><div>操作后 {{r.after || '—'}}</div></details>
                        <button class="button button-secondary" title="{{r.key_id}}" ng-if="r.key_id" ng-click="$ctrl.byKey(r.key_id)">{{r.key_id | limitTo:12}}</button>
                        <span ng-if="r.key_count"> {{r.key_count}} 键 · slot {{r.slot}}</span>
                    </td>
                    <td>{{r.duration_us}} µs</td><td>{{r.outcome}} {{r.code}}<div ng-if="r.gap">此前缺口 {{r.gap}}</div></td>
                </tr></tbody>
            </table></div>
        </section>
    </div>`,
    controller:['Api','Confirm','$window',function(Api,Confirm,win) {
        const c=this;
        let epoch=0;
        let frozen;
        const path='/api/topom/audit/{xauth}';
        c.states={disabled:'未启用',unavailable:'未响应或不支持',ready:'可用'};
        c.outcomes=['ok','error','accepted','local_ok','local_error','rate_limited','policy_denied','backend_error','backend_io','output_error'];
        // 只替换显示名，导出记录和节点标识沿用审计协议。
        c.nodeName=node=>node==='codis-fe'?'Console':node?.replace(/^dashboard\//,'Core/');
        c.date=at=>new Date(at).toLocaleString();
        c.load=before=>{
            if (!before) {
                frozen=new URLSearchParams();
                for (const [k,v] of Object.entries(c.filter)) {
                    if (v!=null && v!=='') frozen.set(k,v instanceof Date?v.getTime():v);
                }
            }
            const query=new URLSearchParams(frozen);
            if (before) query.set('before',before);
            const id=++epoch;
            c.busy=true;
            c.error='';
            return Api.request('GET',c.product,path+'?'+query).then(v=>{
                if (id!==epoch) return;
                c.view=v;
                c.targets=(v.sources||[]).filter(s=>s.enabled && s.token!=='dashboard');
                c.disabled=(v.sources||[]).some(s=>s.state==='disabled');
                c.loss=(v.sources||[]).some(s=>s.storage_error || s.dropped) || (v.records||[]).some(r=>r.gap);
            }).catch(e=>{ if (id===epoch) c.error=Api.errorMessage(e); })
                .finally(()=>{ if (id===epoch) c.busy=false; });
        };
        c.byKey=key=>{ c.filter.key_id=key; c.load(); };
        c.reset=c.$onChanges=()=>{
            c.manage=Api.role(c.product)==='admin';
            c.filter={limit:100,kind:'',outcome:''};
            c.view=c.target=null;
            c.targets=[];
            c.message=c.user=c.prefix='';
            c.seconds=60;
            c.load();
        };
        c.change=start=>{
            const id=epoch;
            const body={operation:start?'start':'stop'};
            if (start) {
                body.seconds=c.seconds;
                body.match={};
                if (c.user) body.match.user=c.user;
                if (c.prefix) Object.assign(body.match,{key:c.prefix,key_type:'prefix'});
            }
            const target=c.targets.find(s=>s.token===c.target);
            if (c.target && !target) { c.error='所选节点已不可用。'; return; }
            c.busy=true;
            const op=start?'开启':'停止';
            Confirm.open({title:op+'临时审计？',message:(target?target.node:'全部已注册 Proxy')+' · 仅对已启用审计的节点生效。',
                details:start?{持续秒数:c.seconds,账号:c.user||'全部',键前缀:c.prefix?'已限定':'全部'}:'常驻写审计保持不变。',
                danger:true,confirmText:'确认'+op
            }).then(()=>{
                if (epoch!==id) return;
                c.prefix='';
                return Api.request('PUT',c.product,path+(target?'?token='+encodeURIComponent(target.token):''),body).then(v=>{
                    if (id!==epoch) return;
                    const rows=v.sources.filter(s=>s.token!=='dashboard');
                    const n=rows.filter(s=>s.state==='ready' && !!s.expires_at===start).length;
                    c.message=op+'确认 '+n+' / '+rows.length+' 个 Proxy。请核对各节点状态。';
                    return c.load();
                }).catch(e=>{ if (id===epoch) { c.error=Api.errorMessage(e); c.busy=false; } });
            },()=>{ if (id===epoch) c.busy=false; });
        };
        c.export=()=>{
            const rows=c.view.records.map(r=>JSON.stringify(r)).join('\n')+'\n';
            const url=win.URL.createObjectURL(new Blob([rows],{type:'application/x-ndjson'}));
            const a=win.document.createElement('a');
            a.href=url;
            a.download='kibikv-audit.jsonl';
            a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(url),1000);
        };
        c.$onDestroy=()=>{epoch++;};
    }]
});

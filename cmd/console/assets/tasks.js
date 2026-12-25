'use strict';

consoleApp.component('tasksPage',{
    bindings:{product:'<'},
    template:`
    <div class="diag-stack">
        <page-header title="任务中心" description="安排诊断计划，查看执行结果，核对异常和中断的任务。"></page-header>
        <header class="card card-header">
            <div><h2 class="card-title">调度队列</h2>
                <p ng-if="$ctrl.view.status==='ready'">并发上限 {{$ctrl.view.limit}} · 等待或执行中 {{$ctrl.active}} · 待核对 {{$ctrl.review}}</p>
                <p role="status" ng-if="$ctrl.view.status==='disabled'">未启用。请在 Core 配置 tasks_enabled 和持久化目录。</p>
                <p role="alert" ng-if="$ctrl.view.status==='storage_error'">本地任务存储不可用。请核对目录、权限和文件，暂停新任务。</p>
            </div>
            <div class="card-actions">
                <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy || $ctrl.draft">刷新任务</button>
                <button class="button button-primary" ng-if="$ctrl.admin && !$ctrl.view.restricted && $ctrl.view.status==='ready'" ng-click="$ctrl.create()" ng-disabled="$ctrl.busy || $ctrl.draft">创建任务</button>
            </div>
        </header>
        <p ng-if="$ctrl.view.restricted" class="inline-alert inline-alert--warning" role="status">当前仅允许核对、归档或取消符合条件的任务。请在 Core 高可用页查看受限原因。</p>
        <p ng-if="$ctrl.view.shared" class="inline-alert">共享调度 · 选主版本 {{$ctrl.view.epoch}} · 执行结果不明时请先核对原节点，避免重复执行。</p>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <loading-skeleton ng-if="$ctrl.busy && !$ctrl.view"></loading-skeleton>
        <form name="edit" class="card diag-stack" ng-if="$ctrl.draft" ng-submit="edit.$valid && $ctrl.submit()">
            <div class="diag-controls">
                <label class="form-label">选择操作<select class="form-control" aria-label="选择操作" ng-model="$ctrl.draft.kind" ng-change="$ctrl.resetPlan()" ng-options="k as v for (k,v) in $ctrl.availableKinds"></select></label>
                <label class="form-label">执行时间（本地，留空立即）<input class="form-control" type="datetime-local" ng-model="$ctrl.at"></label>
                <label class="form-label" ng-if="!$ctrl.view.shared && $ctrl.draft.kind!=='policy-sync' && !$ctrl.upgrade()">失败重试次数<input class="form-control" type="number" required min="0" max="3" ng-model="$ctrl.draft.retries"></label>
                <label class="form-label" ng-if="$ctrl.draft.kind==='policy-sync'">待补发版本<select class="form-control" required aria-label="待补发版本" ng-model="$ctrl.policy"
                    ng-options="k as (k+' #'+v.revision) for (k,v) in $ctrl.view.policies"><option value="">请选择现有版本</option></select></label>
            </div>
            <div ng-if="$ctrl.view.shared" class="diag-controls">
                <label class="form-label">重复间隔（秒，留空仅一次）<input class="form-control" type="number" ng-attr-min="{{$ctrl.draft.kind==='backup-collect'?300:60}}" max="2592000" ng-model="$ctrl.period"></label>
                <label class="form-label" ng-if="$ctrl.period">错过计划时间时<select class="form-control" ng-model="$ctrl.missed">
                    <option value="skip">跳过</option><option value="once">只补一次</option>
                </select></label>
                <label ng-if="$ctrl.view.policy.notifications"><input type="checkbox" ng-model="$ctrl.notify"> 通知执行结果</label>
            </div>
            <section class="diag-stack" ng-if="$ctrl.upgrade()" aria-label="滚动升级预检">
                <div class="diag-controls">
                    <button class="button button-secondary" type="button" ng-disabled="$ctrl.busy" ng-click="$ctrl.preview()">检查升级条件</button>
                    <span>仅允许本机清单指定的构建。按勾选顺序逐台升级，建议先选一台观察。</span>
                </div>
                <div ng-if="$ctrl.plan" class="diag-stack">
                    <div>目标 SHA-256 <code style="overflow-wrap:anywhere">{{$ctrl.plan.digest}}</code></div>
                    <p>已确认 {{$ctrl.plan.available}} 台，升级时至少保留 {{$ctrl.plan.min_online}} 台。单台排空 {{$ctrl.plan.drain_seconds}} 秒，验证 {{$ctrl.plan.verify_seconds}} 秒，观察 {{$ctrl.plan.soak_seconds}} 秒。</p>
                    <p ng-if="$ctrl.plan.available<=$ctrl.plan.min_online" role="alert">当前可用节点不足，无法逐台从流量入口移除 Proxy。</p>
                    <div class="diag-scroll">
                        <table class="diag-table" aria-label="逐台升级顺序">
                            <thead><tr><th>顺序</th><th>Proxy</th><th>状态</th><th>版本 / SHA-256 前缀</th><th>会话</th><th>在途请求</th></tr></thead>
                            <tbody><tr ng-repeat="n in $ctrl.plan.nodes track by n.token">
                                <td><input type="checkbox" aria-label="选择升级 {{n.address}}" ng-model="$ctrl.chosen[n.token]"
                                    ng-change="$ctrl.toggle(n)" ng-disabled="$ctrl.blocked(n)"> {{$ctrl.chosen[n.token] ? $ctrl.order.indexOf(n.token)+1 : ''}}</td>
                                <td>{{n.address}}</td><td>{{n.status==='ready' && n.artifact===$ctrl.plan.digest?'已是目标构建':$ctrl.reasons[n.status]||n.status}}</td>
                                <td>{{n.version||'—'}} <code title="{{n.artifact}}">{{n.artifact.slice(0,12)}}</code></td><td>{{n.clients}}</td><td>{{n.in_flight}}</td>
                            </tr></tbody>
                        </table>
                    </div>
                    <p class="inline-alert inline-alert--warning">部署程序逐台将 Proxy 从流量入口移除，安装完成后恢复流量。已有会话需自行退出。取消或失败后请核对正在处理的节点，不会自动回滚。</p>
                </div>
            </section>
            <div class="diag-controls" ng-if="$ctrl.batch()">
                <label ng-repeat="p in $ctrl.view.proxies"><input type="checkbox" ng-model="$ctrl.chosen[p.token]"> {{p.address}}</label>
                <span ng-if="!$ctrl.view.proxies.length">暂无可用 Proxy</span>
            </div>
            <p ng-if="$ctrl.draft.kind==='policy-sync'">逐台发送已发布版本。节点或版本发生变化时停止，结果不明确时需人工核对。</p>
            <div class="diag-controls">
                <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.draft=null">放弃</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy || edit.$invalid || ($ctrl.upgrade() && !$ctrl.order.length)">预览任务</button>
            </div>
        </form>
        <section class="card diag-stack" ng-if="$ctrl.view.tasks">
            <div class="diag-controls">
                <label class="form-label">搜索任务<input type="search" class="form-control" placeholder="任务编号、类型或创建人" ng-model="$ctrl.term"></label>
                <label class="form-label">任务状态<select class="form-control" aria-label="任务状态" ng-model="$ctrl.state" ng-options="k as v for (k,v) in $ctrl.states"><option value="">全部状态</option></select></label>
            </div>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="调度任务"><thead><tr><th>类型 / 任务编号</th><th>创建人</th><th>计划时间</th><th>状态</th><th>进度 / 次数</th><th>操作</th></tr></thead>
                    <tbody><tr ng-repeat="t in $ctrl.view.tasks | filter:$ctrl.match track by t.id">
                        <td>{{$ctrl.kinds[t.kind]}} {{t.policy}}<br><code>{{t.id}}</code></td><td>{{t.user}}</td><td>{{t.due ? (t.due*1000 | date:'yyyy-MM-dd HH:mm:ss') : '—'}}<small ng-if="$ctrl.view.definitions[t.id].interval_seconds"><br>每 {{$ctrl.view.definitions[t.id].interval_seconds}} 秒 · {{$ctrl.view.definitions[t.id].missed==='once'?'只补一次':'跳过'}}</small></td>
                        <td>{{$ctrl.states[t.state] || t.state}}</td><td>{{t.progress}}% · {{t.attempt}} 次</td>
                        <td><button class="button button-secondary" ng-click="$ctrl.show=t.id">日志</button>
                            <button ng-if="$ctrl.admin && (!$ctrl.view.shared || t.state==='queued') && $ctrl.actions[t.state] && (t.state!=='failed'||(t.attempt<8 && t.kind!=='proxy-rollout'))" class="button button-secondary" ng-disabled="$ctrl.busy||$ctrl.draft" ng-click="$ctrl.change(t)">{{$ctrl.actions[t.state][1]}}</button></td>
                    </tr></tbody>
                </table>
                <p ng-if="!($ctrl.view.tasks|filter:$ctrl.match).length">没有匹配的任务</p>
            </div>
            <div ng-repeat="t in $ctrl.view.tasks | filter:$ctrl.selected track by t.id"><div>
                <h3>执行日志 · {{t.id}}</h3>
                <change-record ng-if="t.kind==='proxy-rollout'" kind="rollout" product="$ctrl.product" source="t" identity="t.id"></change-record>
                <p ng-if="t.state==='review'">执行结果待核对。先检查目标节点和已生效版本，归档不会再次执行。</p>
                <p ng-if="t.kind==='proxy-rollout'">目标 SHA-256 <code style="overflow-wrap:anywhere">{{t.digest}}</code> · 共 {{t.targets.length}} 台</p>
                <p ng-if="t.revision">{{t.policy}} #{{t.revision}} · {{t.digest}}</p>
                <p ng-repeat="row in t.log track by $index">{{row.at*1000 | date:'MM-dd HH:mm:ss'}}　{{row.message}}</p>
            </div></div>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view.shared">
            <h2 class="card-title">执行记录</h2>
            <p ng-if="!$ctrl.view.windows.length">尚未生成执行记录</p>
            <div class="diag-scroll" ng-if="$ctrl.view.windows.length">
                <table class="diag-table" aria-label="执行记录">
                    <thead><tr><th>任务 / 计划时间</th><th>原执行节点 / 选主版本</th><th>状态 / 结果</th><th>通知</th><th>归档文件</th><th>核对</th></tr></thead>
                    <tbody><tr ng-repeat="w in $ctrl.view.windows | filter:$ctrl.match | orderBy:'-scheduled_at' track by w.id+'-'+w.scheduled_at">
                        <td><code>{{w.id}}</code><br>{{w.scheduled_at*1000 | date:'yyyy-MM-dd HH:mm:ss'}} · v{{w.version}}</td>
                        <td>{{w.node}} / {{w.epoch}}</td>
                        <td><span title="{{w.state}}">{{$ctrl.status(w.state)}}</span> · <span title="{{w.outcome}}">{{$ctrl.status(w.outcome)}}</span><br>{{w.result}}</td>
                        <td><span title="{{w.notification.state}}">{{$ctrl.status(w.notification.state)}}</span><br>{{w.notification.node}}</td>
                        <td>{{$ctrl.files[$ctrl.checked[w.archive_id] || w.file_status] || '—'}}
                            <button class="button button-secondary" ng-if="w.artifact && w.file_status!=='origin_only'" ng-click="$ctrl.verify(w)" ng-disabled="$ctrl.busy">核验文件</button></td>
                        <td><button class="button button-secondary" ng-if="$ctrl.admin && $ctrl.unresolved(w)" ng-click="$ctrl.ack(w)" ng-disabled="$ctrl.busy || $ctrl.draft">核对并归档</button>
                            <button class="button button-secondary" ng-if="$ctrl.admin && $ctrl.canCancel(w)" ng-click="$ctrl.cancelClaim(w)" ng-disabled="$ctrl.busy || $ctrl.draft">取消本次执行并停止后续调度</button>
                            <span ng-if="!$ctrl.unresolved(w) && !$ctrl.canCancel(w)">—</span></td>
                    </tr></tbody>
                </table>
            </div>
        </section>
        <section class="card diag-stack" ng-if="!$ctrl.view.shared && $ctrl.view.observed">
            <h2 class="card-title">其他模块的任务</h2><p>仅展示已采集状态。操作和详细日志请回到原模块查看。</p>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="其他模块的任务"><thead><tr><th>来源 / 编号</th><th>阶段</th><th>已观测进度</th><th>最后变更</th></tr></thead>
                    <tbody><tr ng-repeat="t in $ctrl.view.observed | filter:$ctrl.match">
                        <td>{{$ctrl.sources[t.kind]}}<br><code>{{t.id}}</code></td><td>{{$ctrl.states[t.state]||t.state}}</td><td>{{t.progress}}% · {{t.detail}}</td><td>{{t.updated*1000 | date:'yyyy-MM-dd HH:mm:ss'}}</td>
                    </tr></tbody>
                </table>
            </div>
        </section>
    </div>`,
    controller:['Api','Confirm','$interval','$scope',function(Api,Confirm,$interval,scope){
        const c=this, path='/api/topom/tasks/{xauth}';
        let epoch=0;
        c.files={origin_only:'仅可在原执行节点查看',verification_required:'待核验',verified_at_completion:'完成时已核验',verified:'本次核验通过',unverified:'未通过核验'};
        c.unresolved=w=>w.state==='review'||w.notification?.state==='unknown';
        c.canCancel=w=>{
            const d=c.view.definitions?.[w.id];
            return w.state==='claimed' && w.outcome==='not_sent' && w.epoch<c.view.epoch &&
                d?.state==='running' && d.last_window===w.scheduled_at && d.definition_version===w.definition_version;
        };
        c.ack=w=>c.confirm({id:w.id,action:'ack',version:w.version,scheduled_at:w.scheduled_at,isolation_confirmed:true},
            '确认归档这条执行记录','请先确认原执行节点已隔离，并核实执行结果、目标状态和通知接收情况。' +
            (w.state==='review'?'归档会停止后续调度。':'仅归档本次通知记录。')+'原结果将保留，任务和通知都不会重发。',
            [w.id,new Date(w.scheduled_at*1000).toLocaleString(),w.node+' · 选主版本 '+w.epoch+' · 执行记录版本 '+w.version]);
        c.cancelClaim=w=>c.confirm({id:w.id,action:'cancel',version:c.view.definitions[w.id].version},'取消本次执行并停止后续调度',
            '仅可取消尚未发送的任务。已提交的任务无法取消。',[w.id,w.node+' · 选主版本 '+w.epoch,new Date(w.scheduled_at*1000).toLocaleString()]);
        c.verify=w=>{
            const id=++epoch;c.busy=true;c.error='';
            Api.request('GET',c.product,'/api/topom/tasks/archive/{xauth}/'+encodeURIComponent(w.archive_id))
                .then(v=>{if(id===epoch && v.archive_id===w.archive_id)c.checked[w.archive_id]=v.file_status;})
                .catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.kinds={'backup-collect':'归档已有 RDB',health:'健康诊断','rebalance-preview':'均衡预览','proxy-probe':'Proxy 批量探测','policy-sync':'配置补发','proxy-rollout':'Proxy 滚动升级'};
        c.sources={backup:'备份归档',rdb:'RDB 分析',migration:'数据迁移',pitr:'PITR',slots:'slot 迁移',rebalance:'均衡提交'};
        c.states={queued:'已排队',running:'运行中',canceling:'正在取消',canceled:'已取消',failed:'失败',succeeded:'成功',review:'待核对',closed:'已归档'};
        const statuses={...c.states,claimed:'已领取',submitted:'已提交',skipped:'已跳过',
            not_sent:'未发送',unknown:'结果未知',confirmed:'结果已确认'};
        c.status=value=>Object.hasOwn(statuses,value)?statuses[value]:value||'—';
        c.actions={queued:['cancel','取消任务'],running:['cancel','取消任务'],failed:['retry','重试'],review:['ack','核对并归档']};
        c.selected=t=>c.show===t.id;
        c.match=t=>(!c.state||c.state===t.state)&&[t.id,t.kind,c.kinds[t.kind]||c.sources[t.kind],t.user,t.policy].join(' ').toLowerCase().includes((c.term||'').trim().toLowerCase());
        c.load=body=>{
            const id=++epoch;
            c.busy=true;c.error='';
            return Api.request(body?'PUT':'GET',c.product,path,body).then(v=>{
                if(body && (v?.state==='committed'||v==='OK') && id===epoch){
                    c.draft=null;
                    return Api.request('GET',c.product,path);
                }
                return v;
            }).then(v=>{
                if(id!==epoch)return;
                if(c.view?.epoch!==v.epoch)c.checked={};
                c.view=v;
                c.availableKinds={...c.kinds};
                if(!v.shared || !v.policy?.archive)delete c.availableKinds['backup-collect'];
                if(v.shared)delete c.availableKinds['policy-sync'];
                if(v.shared || !v.rollout)delete c.availableKinds['proxy-rollout'];
                c.draft=null;
                c.active=v.tasks?.filter(t=>['queued','running','canceling'].includes(t.state)).length||0;
                c.review=v.shared?v.windows.filter(c.unresolved).length:v.tasks?.filter(t=>t.state==='review').length||0;
                if(body)c.show=body.id;
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e)+'。请刷新并核对任务记录。';})
                .finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.upgrade=()=>c.draft?.kind==='proxy-rollout';
        c.resetPlan=()=>{epoch++;c.chosen={};c.order=[];c.plan=null;c.busy=false;c.error='';};
        c.reasons={ready:'可升级',offline:'未就绪',unknown:'旧版或探测失败',draining:'正在排空',disabled:'未启用升级',
            routes:'路由不匹配',acl:'ACL 不一致',policy:'策略不一致',qps:'限流版本不一致',tls:'证书过期'};
        c.preview=()=>{
            c.resetPlan();
            const id=epoch;c.busy=true;
            return Api.request('GET',c.product,'/api/topom/tasks/rollout/{xauth}').then(v=>{
                if(id===epoch)c.plan=v;
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.blocked=n=>c.busy||n.status!=='ready'||n.artifact===c.plan.digest||c.plan.available<=c.plan.min_online||
            (c.order.length>=8&&!c.chosen[n.token]);
        c.toggle=n=>{
            c.order=c.order.filter(t=>t!==n.token);
            if(c.chosen[n.token])c.order.push(n.token);
        };
        c.batch=()=>['policy-sync','proxy-probe'].includes(c.draft?.kind);
        c.create=()=>{
            c.at=c.policy=c.period=null;c.missed='skip';c.notify=false;c.resetPlan();
            c.id=Array.from(crypto.getRandomValues(new Uint32Array(3)),n=>n.toString(16).padStart(8,'0')).join('');
            c.draft={kind:'health',retries:0};
        };
        c.confirm=(body,title,message,details)=>{
            const id=epoch;c.busy=true;
            const record=body.spec?.kind==='proxy-rollout'?{kind:'rollout',product:c.product,
                source:{targets:body.spec.targets.length, available:c.plan.available, min_online:c.plan.min_online,
                    drain_seconds:c.plan.drain_seconds,verify_seconds:c.plan.verify_seconds}}:null;
            return Confirm.open({title:title+'？',message,details,record,confirmText:body.isolation_confirmed?'我已核实，确认归档':'确认操作',danger:true})
                .then(()=>{if(id===epoch)return c.load(body);},()=>{if(id===epoch)c.busy=false;});
        };
        c.submit=()=>{
            const spec={...c.draft,at:c.at?Math.floor(+c.at/1000):0};
            if(spec.at && (spec.at*1000<=Date.now()||spec.at*1000>Date.now()+30*86400000)){c.error='执行时间需在未来 30 天内。';return;}
            if(c.upgrade()){
                if(!c.order.length||c.order.length>8||!c.plan)return;
                Object.assign(spec,{targets:[...c.order],digest:c.plan.digest,plan_digest:c.plan.plan_digest,retries:0});
                const list=c.order.map((t,i)=>(i+1)+' · '+c.plan.nodes.find(n=>n.token===t).address);
                list.push('SHA-256 '+spec.digest);
                return c.confirm({id:c.id,action:'create',spec},'按序滚动升级 Proxy',
                    (c.at?c.at.toLocaleString():'立即排队')+' · 逐台将 Proxy 从流量入口移除并替换进程，至少保留 '+c.plan.min_online+' 台。异常时停止并人工核对。',list);
            }
            const selected=(c.view.proxies||[]).filter(p=>c.chosen[p.token]);
            if(c.batch()){
                spec.targets=selected.map(p=>p.token);
                if(!spec.targets.length||spec.targets.length>128){c.error='请选择 1 至 128 台 Proxy。';return;}
            }
            if(c.view.shared){
                const body={id:c.id,action:'create',spec,notify:!!c.notify};
                if(c.period)Object.assign(body,{interval_seconds:c.period,missed:c.missed});
                const when=c.at?c.at.toLocaleString():'立即排队';
                const repeat=c.period?'每 '+c.period+' 秒，错过时'+(c.missed==='once'?'只补一次':'跳过'):'仅执行一次';
                return c.confirm(body,c.kinds[spec.kind],when+' · '+repeat+(c.notify?' · 通知执行结果':''),
                    c.batch()?selected.map(p=>p.address):spec.kind==='backup-collect'?'仅归档现有 RDB 文件。':'仅执行只读分析。');
            }
            if(spec.kind==='policy-sync')Object.assign(spec,c.view.policies[c.policy],{policy:c.policy,retries:0});
            const msg=(c.at?c.at.toLocaleString():'立即排队')+' · '+(spec.policy?spec.policy+' #'+spec.revision:'失败重试 '+spec.retries+' 次');
            return c.confirm({id:c.id,action:'create',spec},c.kinds[spec.kind],msg,c.batch()?selected.map(p=>p.address):'仅执行只读分析。');
        };
        c.change=t=>{
            const [action,title]=c.actions[t.state];
            return c.confirm({id:t.id,version:t.version,action},title,t.id,action==='ack'?'请先核实执行结果和目标状态。归档不会重试。':'已完成的节点操作不会回退。');
        };
        c.$onChanges=()=>{c.checked={};c.admin=Api.role(c.product)==='admin';c.view=c.show=c.draft=c.term=c.state=null;c.load();};
        const refresh=()=>{if(!c.busy&&!c.draft&&c.view?.status==='ready')c.load();};
        const timer=$interval(refresh,5000);
        c.$onDestroy=()=>{epoch++;$interval.cancel(timer);};
        scope.$on('cluster:refreshRequested',(_,v)=>{if(v?.product===c.product)refresh();});
    }]
});

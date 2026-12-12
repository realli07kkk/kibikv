'use strict';

dashboard.component('tasksPage',{
    bindings:{product:'<'},
    template:`
    <div class="diag-stack">
        <page-header title="任务中心" description="按计划执行诊断和指定节点的配置补发，核对其他模块发起的任务。"></page-header>
        <header class="card card-header">
            <div><h2 class="card-title">调度队列</h2>
                <p ng-if="$ctrl.view.status==='ready'">并发上限 {{$ctrl.view.limit}} · 等待或执行中 {{$ctrl.active}} · 待核对 {{$ctrl.review}}</p>
                <p role="status" ng-if="$ctrl.view.status==='disabled'">未启用。请在 Dashboard 配置 tasks_enabled 和持久化目录。</p>
                <p role="alert" ng-if="$ctrl.view.status==='storage_error'">本地任务存储不可用。请核对目录、权限和文件，暂停新任务。</p>
            </div>
            <div class="card-actions">
                <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy || $ctrl.draft">刷新任务</button>
                <button class="button button-primary" ng-if="$ctrl.admin && $ctrl.view.status==='ready'" ng-click="$ctrl.create()" ng-disabled="$ctrl.busy || $ctrl.draft">创建任务</button>
            </div>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <loading-skeleton ng-if="$ctrl.busy && !$ctrl.view"></loading-skeleton>
        <form name="edit" class="card diag-stack" ng-if="$ctrl.draft" ng-submit="edit.$valid && $ctrl.submit()">
            <div class="diag-controls">
                <label class="form-label">选择操作<select class="form-control" aria-label="选择操作" ng-model="$ctrl.draft.kind" ng-options="k as v for (k,v) in $ctrl.kinds"></select></label>
                <label class="form-label">执行时间（本地，留空立即）<input class="form-control" type="datetime-local" ng-model="$ctrl.at"></label>
                <label class="form-label" ng-if="$ctrl.draft.kind!=='policy-sync'">失败重试次数<input class="form-control" type="number" required min="0" max="3" ng-model="$ctrl.draft.retries"></label>
                <label class="form-label" ng-if="$ctrl.draft.kind==='policy-sync'">待补发版本<select class="form-control" required aria-label="待补发版本" ng-model="$ctrl.policy"
                    ng-options="k as (k+' #'+v.revision) for (k,v) in $ctrl.view.policies"><option value="">请选择现有版本</option></select></label>
            </div>
            <div class="diag-controls" ng-if="$ctrl.batch()">
                <label ng-repeat="p in $ctrl.view.proxies"><input type="checkbox" ng-model="$ctrl.chosen[p.token]"> {{p.address}}</label>
                <span ng-if="!$ctrl.view.proxies.length">暂无可用 Proxy</span>
            </div>
            <p ng-if="$ctrl.draft.kind==='policy-sync'">逐台发送已发布版本。节点或版本发生变化时停止，结果不明确时需人工核对。</p>
            <div class="diag-controls">
                <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.draft=null">放弃</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy || edit.$invalid">预览任务</button>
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
                        <td>{{$ctrl.kinds[t.kind]}} {{t.policy}}<br><code>{{t.id}}</code></td><td>{{t.user}}</td><td>{{t.due*1000 | date:'yyyy-MM-dd HH:mm:ss'}}</td>
                        <td>{{$ctrl.states[t.state]}}</td><td>{{t.progress}}% · {{t.attempt}} 次</td>
                        <td><button class="button button-secondary" ng-click="$ctrl.show=t.id">日志</button>
                            <button ng-if="$ctrl.admin && $ctrl.actions[t.state] && (t.state!=='failed'||t.attempt<8)" class="button button-secondary" ng-disabled="$ctrl.busy||$ctrl.draft" ng-click="$ctrl.change(t)">{{$ctrl.actions[t.state][1]}}</button></td>
                    </tr></tbody>
                </table>
                <p ng-if="!($ctrl.view.tasks|filter:$ctrl.match).length">没有匹配的任务</p>
            </div>
            <div ng-repeat="t in $ctrl.view.tasks | filter:$ctrl.selected track by t.id"><div>
                <h3>执行日志 · {{t.id}}</h3>
                <p ng-if="t.state==='review'">执行结果待核对。先检查目标节点和已生效版本，归档不会再次执行。</p>
                <p ng-if="t.revision">{{t.policy}} #{{t.revision}} · {{t.digest}}</p>
                <p ng-repeat="row in t.log track by $index">{{row.at*1000 | date:'MM-dd HH:mm:ss'}}　{{row.message}}</p>
            </div></div>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view.observed">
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
        c.kinds={health:'健康诊断','rebalance-preview':'均衡预览','proxy-probe':'Proxy 批量探测','policy-sync':'配置补发'};
        c.sources={backup:'备份归档',rdb:'RDB 分析',migration:'数据迁移',pitr:'PITR',slots:'Slot 迁移',rebalance:'均衡提交'};
        c.states={queued:'已排队',running:'运行中',canceling:'正在取消',canceled:'已取消',failed:'失败',succeeded:'成功',review:'待核对',closed:'已归档'};
        c.actions={queued:['cancel','取消任务'],running:['cancel','取消任务'],failed:['retry','重试'],review:['ack','已核对并归档']};
        c.selected=t=>c.show===t.id;
        c.match=t=>(!c.state||c.state===t.state)&&[t.id,t.kind,c.kinds[t.kind]||c.sources[t.kind],t.user,t.policy].join(' ').toLowerCase().includes((c.term||'').trim().toLowerCase());
        c.load=body=>{
            const id=++epoch;
            c.busy=true;c.error='';
            return Api.request(body?'PUT':'GET',c.product,path,body).then(v=>{
                if(id!==epoch)return;
                c.view=v;
                c.draft=null;
                c.active=v.tasks?.filter(t=>['queued','running','canceling'].includes(t.state)).length||0;
                c.review=v.tasks?.filter(t=>t.state==='review').length||0;
                if(body)c.show=body.id;
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e)+'。请刷新并核对任务记录。';})
                .finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.batch=()=>['policy-sync','proxy-probe'].includes(c.draft?.kind);
        c.create=()=>{
            c.at=c.policy=null;c.chosen={};
            c.id=Array.from(crypto.getRandomValues(new Uint32Array(3)),n=>n.toString(16).padStart(8,'0')).join('');
            c.draft={kind:'health',retries:0};
        };
        c.confirm=(body,title,message,details)=>{
            const id=epoch;c.busy=true;
            return Confirm.open({title:title+'？',message,details,confirmText:'确认操作',danger:true})
                .then(()=>{if(id===epoch)return c.load(body);},()=>{if(id===epoch)c.busy=false;});
        };
        c.submit=()=>{
            const spec={...c.draft,at:c.at?Math.floor(+c.at/1000):0};
            if(spec.at && (spec.at*1000<=Date.now()||spec.at*1000>Date.now()+30*86400000)){c.error='执行时间需在未来 30 天内。';return;}
            const selected=(c.view.proxies||[]).filter(p=>c.chosen[p.token]);
            if(c.batch()){
                spec.targets=selected.map(p=>p.token);
                if(!spec.targets.length||spec.targets.length>128){c.error='请选择 1 至 128 台 Proxy。';return;}
            }
            if(spec.kind==='policy-sync')Object.assign(spec,c.view.policies[c.policy],{policy:c.policy,retries:0});
            const msg=(c.at?c.at.toLocaleString():'立即排队')+' · '+(spec.policy?spec.policy+' #'+spec.revision:'失败重试 '+spec.retries+' 次');
            return c.confirm({id:c.id,action:'create',spec},c.kinds[spec.kind],msg,c.batch()?selected.map(p=>p.address):'仅执行只读分析。');
        };
        c.change=t=>{
            const [action,title]=c.actions[t.state];
            return c.confirm({id:t.id,version:t.version,action},title,t.id,action==='ack'?'确认已核对执行结果。归档不会重试。':'已完成的节点操作不会回退。');
        };
        c.$onChanges=()=>{c.admin=Api.role(c.product)==='admin';c.view=c.show=c.draft=c.term=c.state=null;c.load();};
        const refresh=()=>{if(!c.busy&&!c.draft&&c.view?.status==='ready')c.load();};
        const timer=$interval(refresh,5000);
        c.$onDestroy=()=>{epoch++;$interval.cancel(timer);};
        scope.$on('cluster:refreshRequested',(_,v)=>{if(v?.product===c.product)refresh();});
    }]
});

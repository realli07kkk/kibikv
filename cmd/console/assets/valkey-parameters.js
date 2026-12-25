'use strict';

consoleApp.component('valkeyParameters',{
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack">
        <header class="card-header">
            <div><h2 class="card-title">Valkey 在线参数 #{{$ctrl.view.revision||0}}</h2>
                <p>按节点读取 CONFIG INFO 和 GET。默认值取自内置 9.2.2，运行值可能来自不同的启动配置。</p></div>
            <div class="card-actions">
                <button class="button button-secondary" ng-click="$ctrl.load(0)" ng-disabled="$ctrl.busy">重新查询</button>
                <button class="button button-secondary" ng-if="$ctrl.offset" ng-disabled="$ctrl.busy" ng-click="$ctrl.load($ctrl.offset-64)">上一页</button>
                <button class="button button-secondary" ng-if="$ctrl.view.next" ng-disabled="$ctrl.busy" ng-click="$ctrl.load($ctrl.view.next)">下一页</button>
            </div>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <div role="status" ng-if="$ctrl.receipt">
            <strong>{{$ctrl.receipt.complete?'运行值均已确认':'有节点未确认，请核对后重试'}} · #{{$ctrl.receipt.revision}}</strong>
            <div ng-repeat="n in $ctrl.receipt.nodes">{{n.address}} · {{$ctrl.status[n.status]||n.status}}</div>
        </div>
        <loading-skeleton ng-if="$ctrl.busy && !$ctrl.view"></loading-skeleton>
        <div class="diag-controls" ng-if="$ctrl.view">
            <label class="form-label">引擎参数<select class="form-control" ng-model="$ctrl.key" ng-options="k as k group by $ctrl.view.definitions[k].category for k in $ctrl.keys" ng-change="$ctrl.pick()"></select></label>
            <label class="form-label">Group 筛选<select class="form-control" ng-model="$ctrl.group" ng-options="g for g in $ctrl.groups" ng-change="$ctrl.filter()"><option value="">本页全部</option></select></label>
            <label class="form-label">角色筛选<select class="form-control" ng-model="$ctrl.role" ng-change="$ctrl.filter()"><option value="">主库和副本</option><option value="primary">主库</option><option value="replica">副本</option></select></label>
            <label><input type="checkbox" ng-model="$ctrl.only" ng-change="$ctrl.filter()"> 仅看未达目标</label>
        </div>
        <p class="form-hint" ng-if="$ctrl.key">默认值 {{$ctrl.print($ctrl.view.definitions[$ctrl.key].default)}} {{$ctrl.view.definitions[$ctrl.key].unit}} · {{$ctrl.view.definitions[$ctrl.key].type}}。范围来自节点，内核可能按编译选项拒绝变更。</p>
        <div class="diag-scroll" ng-if="$ctrl.view"><table class="diag-table" aria-label="Valkey 运行值">
            <thead><tr><th>Group / 节点</th><th>版本 / 角色</th><th>运行值</th><th>目标值</th><th>范围 / 标记</th><th>状态</th></tr></thead>
            <tbody><tr ng-repeat="n in $ctrl.visible">
                <td><label><input type="checkbox" ng-if="$ctrl.admin" ng-model="$ctrl.selected[n.address]" ng-disabled="$ctrl.busy || n.status!=='ok'"> G{{n.group}} · {{n.address}}</label></td>
                <td>{{n.version}} · {{n.role==='primary'?'主库':'副本'}}</td><td>{{$ctrl.print(n.current[$ctrl.key])}}</td><td>{{$ctrl.print(n.target[$ctrl.key])}}</td>
                <td>{{$ctrl.limits(n.metadata[$ctrl.key])}}</td><td>{{n.drift.includes($ctrl.key)?'未达目标':$ctrl.status[n.status]||n.status}}</td>
            </tr></tbody>
        </table><p ng-if="!$ctrl.visible.length">本页没有匹配节点。</p></div>
        <div class="diag-stack" ng-if="$ctrl.view && $ctrl.admin && !$ctrl.busy">
            <div class="diag-controls">
                <label class="form-label">新值<input class="form-control" maxlength="1024" ng-model="$ctrl.value" placeholder="按原始单位输入"></label>
                <button class="button button-secondary" ng-click="$ctrl.stage()">加入变更</button>
                <label><input type="checkbox" ng-model="$ctrl.rewrite"> 回读通过后重写整个配置文件</label>
            </div>
            <div class="diag-controls" ng-repeat="(k,val) in $ctrl.draft">
                <strong>{{k}} → {{$ctrl.print(val)}}</strong><button class="button button-secondary" ng-click="$ctrl.remove(k)">移除</button>
            </div>
            <p class="form-hint">先加入变更，再勾选本页最多 32 台节点。重新查询或翻页会清空草稿。变更内存、淘汰或持久化设置可能影响数据，回滚仅恢复参数。</p>
            <button class="button button-primary" ng-click="$ctrl.submit()">预览引擎变更</button>
        </div>
        <details ng-if="$ctrl.view.batches.length">
            <summary>引擎变更与回滚</summary>
            <p class="form-hint">勾选原批次中仍保持发布值的节点，按各节点变更前的值回滚。未执行或发生漂移的节点需单独核对。</p>
            <div ng-repeat="b in $ctrl.view.batches" class="diag-stack">
                <div class="diag-controls"><strong>#{{b.revision}} · {{b.updated_at*1000 | date:'yyyy-MM-dd HH:mm:ss'}} · {{b.rewrite?'请求重写':'仅运行时'}}</strong>
                    <button ng-if="$ctrl.admin" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.submit(b)">撤销第 {{b.revision}} 批</button></div>
                <div ng-repeat="item in b.changes">{{item.address}}<div ng-repeat="(k,v) in item.after">{{k}} · {{$ctrl.print(item.before[k])}} → {{$ctrl.print(v)}}</div></div>
            </div>
        </details>
    </section>`,

controller:['Api','Confirm',function(Api,Confirm){
        const c=this, path='/api/topom/parameters/valkey/{xauth}';
        let epoch=0;
        c.status={ok:'已确认',denied:'权限不足',stale:'节点或值已变更',not_sent:'未下发',invalid_reserve:'检查预留连接和优先网段',
            rejected:'内核拒绝',invalid_value:'值不符合约束',unstable:'拓扑未稳定',unsupported:'节点不支持',role_mismatch:'角色不一致',
            rewrite_unconfirmed:'运行值已确认，重写未确认',rewrite_skipped:'运行值已确认，未重写',mismatch:'回读不一致',unknown:'结果未知'};
        c.print=v=>v===''?'空字符串':v??'—';
        c.limits=m=>m?[m.range?.join(' 至 ')||m.values?.join(' / ')||(m.type==='bool'?'yes / no':''),m.flags?.join(' · ')].filter(Boolean).join(' · ')||'—':'不可用';
        c.filter=()=>{
            c.selected={};
            c.visible=c.view.nodes.filter(n=>(!c.group||n.group===c.group)&&(!c.role||n.role===c.role)&&(!c.only||n.drift?.includes(c.key)));
        };
        c.pick=()=>{c.value=c.draft[c.key]??''; if(c.only)c.filter();};
        c.load=(offset,receipt)=>{
            const id=++epoch;
            c.error=''; c.busy=true; c.receipt=receipt;
            c.offset=offset; c.selected={}; c.draft={}; c.rewrite=c.only=false;
            c.role=''; c.group=null; c.view=null;
            return Api.request('GET',c.product,path+(offset?'?offset='+offset:'')).then(v=>{
                if(id!==epoch)return;
                c.view=v;
                c.keys=Object.keys(v.definitions).sort();
                c.groups=[...new Set(v.nodes.map(n=>n.group))];
                if(!c.keys.includes(c.key))c.key=c.keys[0];
                c.pick(); c.filter();
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.stage=()=>{
            c.error='';
            if(!c.value&&!['priority-subnets','save'].includes(c.key)){c.error='请输入参数值。';return;}
            c.draft[c.key]=c.value;
        };
        c.remove=k=>{delete c.draft[k];};
        c.submit=batch=>{
            if(c.busy||!c.admin)return;
            c.error='';
            const id=epoch, v=c.view, selected=c.visible.filter(n=>c.selected[n.address]);
            if(!selected.length||selected.length>32){c.error='请勾选 1 至 32 台节点。';return;}
            if(!batch&&(!Object.keys(c.draft).length||Object.keys(c.draft).length>16)){c.error='请先加入 1 至 16 项变更。';return;}
            const nodes=[], details=[];
            for(const n of selected){
                const before={}, saved=batch?.changes.find(d=>d.address===n.address&&d.group===n.group&&d.index===n.index);
                if(batch&&!saved){c.error='勾选的节点不属于该批次或角色已变更。';return;}
                for(const [k,val] of Object.entries(saved?saved.before:c.draft)){
                    const old=n.current?.[k];
                    if(old==null || (saved&&old!==saved.after[k])){c.error=n.address+' 的 '+k+' 缺测或已发生变化。';return;}
                    before[k]=old;
                    details.push(n.address+' · '+k+'　'+c.print(old)+' → '+c.print(val));
                }
                nodes.push({group:n.group,index:n.index,run_id:n.run_id,before});
            }
            const body={expected_revision:v.revision,topology:v.topology,nodes,rewrite:c.rewrite,confirm:c.rewrite?'REWRITE':'APPLY',
                ...(batch?{rollback:batch.revision}:{values:{...c.draft}})};
            c.busy=true;
            return Confirm.open({title:batch?'按节点回滚引擎参数？':'发布引擎参数？',danger:true,details,
                message:(c.rewrite?'将重写整个节点配置文件，可能同时持久化其他运行时修改。':'仅修改运行值，重启后可能恢复。')+'各节点独立执行，已淘汰的数据无法由参数回滚恢复。',confirmText:'确认下发'})
                .then(()=>{
                    if(id!==epoch)return;
                    return Api.request('PUT',c.product,path,body).then(r=>{if(id===epoch)return c.load(c.offset,r);})
                        .catch(e=>{if(id===epoch){c.error=Api.errorMessage(e)+'。请重新查询运行值。';c.busy=false;}});
                },()=>{if(id===epoch)c.busy=false;});
        };
        c.$onChanges=()=>{c.admin=Api.role(c.product)==='admin';c.load(0);};
        c.$onDestroy=()=>{epoch++;};
    }]
});

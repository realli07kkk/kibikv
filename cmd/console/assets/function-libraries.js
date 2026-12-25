'use strict';

consoleApp.component('functionLibraries',{
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack" aria-label="Valkey 函数库">
        <header class="card-header">
            <div><h2 class="card-title">函数库 · #{{$ctrl.view.revision||0}}</h2>
            <p>主库发布，副本通过复制同步。按原始源码计算 SHA-256，列表和历史不返回源码。</p></div>
            <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">核对函数库</button>
        </header>
        <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
        <p ng-if="$ctrl.view&&!$ctrl.view.enabled" role="status">函数库管理已关闭。按需在 Core 开启 function_management_enabled。</p>
        <div ng-if="$ctrl.receipt" role="status">
            <strong>{{$ctrl.receipt.complete?'所选节点已确认':'部分节点未确认，请核对实际摘要'}} · #{{$ctrl.receipt.revision}}</strong>
            <div ng-repeat="n in $ctrl.receipt.nodes">{{n.address}} · {{$ctrl.status[n.status]||n.status}}</div>
        </div>
        <div class="diag-stack" ng-if="$ctrl.view.enabled">
            <div class="diag-controls">
                <label class="form-label">库名<input class="form-control" ng-model="$ctrl.name" maxlength="128" ng-change="$ctrl.pick()" autocomplete="off"></label>
                <label class="form-label">已知库<select class="form-control" ng-model="$ctrl.known" ng-change="$ctrl.name=$ctrl.known;$ctrl.pick()" ng-options="x for x in $ctrl.names"><option value="">选择库</option></select></label>
                <span>新组补齐 · {{$ctrl.view.backfill?'已开启':'已关闭'}}</span>
                <span ng-if="$ctrl.different" class="inline-alert inline-alert--warning">所选库的节点覆盖或摘要不一致</span>
            </div>
            <label ng-if="$ctrl.admin"><input type="checkbox" ng-model="$ctrl.all" ng-change="$ctrl.selection={}"> 全量发布，包含后续新组的默认目标</label>
            <div class="diag-scroll"><table class="diag-table" aria-label="函数库覆盖">
                <thead><tr><th>选择组</th><th>节点</th><th>状态</th><th>实际摘要</th><th>目标摘要</th><th>函数数</th></tr></thead>
                <tbody><tr ng-repeat="n in $ctrl.rows track by n.address">
                    <td><label ng-if="n.index===0"><input type="checkbox" ng-if="$ctrl.admin" ng-attr-aria-label="选择组 {{n.group}}" ng-disabled="$ctrl.all||n.status!=='ok'" ng-model="$ctrl.selection[n.group]"> G{{n.group}}</label></td>
                    <td>{{n.address}} · {{n.index?'副本':'主库'}}</td>
                    <td>{{n.status!=='ok'?($ctrl.status[n.status]||n.status):(n.mismatch?'偏离目标':n.target?'一致':'未托管')}}</td>
                    <td><details ng-if="n.actual"><summary>{{n.actual.hash.slice(0,12)}}…</summary><code>{{n.actual.hash}}</code></details><span ng-if="!n.actual">{{n.status==='ok'?'缺失':'未知'}}</span></td>
                    <td><details ng-if="n.target&&n.target!=='-'"><summary>{{n.target.slice(0,12)}}…</summary><code>{{n.target}}</code></details>{{n.target==='-'?'移除':(!n.target?'—':'')}}</td>
                    <td>{{n.actual.functions||0}}</td>
                </tr></tbody>
            </table></div>
            <div class="diag-stack" ng-if="$ctrl.admin">
                <label class="form-label">Lua 源码<textarea class="form-control" rows="6" placeholder="#!lua name=inventory" spellcheck="false" autocomplete="off" ng-trim="false" ng-model="$ctrl.source"></textarea></label>
                <p>首行使用 #!lua name=库名。仅提交已审查、不含密钥的代码。源码随版本存入协调器。补发会替换所选组中已偏离目标的同名库。</p>
                <div class="diag-controls">
                    <button class="button button-primary" ng-disabled="$ctrl.busy||!$ctrl.source" ng-click="$ctrl.submit('publish')">发布函数库</button>
                    <button class="button button-secondary" ng-disabled="$ctrl.busy||!$ctrl.managed" ng-click="$ctrl.submit('repair')">补发当前版本</button>
                    <button class="button button-danger" ng-disabled="$ctrl.busy||!$ctrl.managed" ng-click="$ctrl.submit('remove')">移除托管库</button>
                </div>
            </div>
            <details><summary>函数库版本历史</summary>
                <div ng-repeat="v in $ctrl.view.versions" class="diag-stack">
                    <div class="diag-controls">
                        <b>#{{v.revision}} · {{v.name}}</b><span>{{$ctrl.actions[v.action]}} · {{v.all?'全量':'G'+v.groups.join('、G')}} · {{v.updated_at*1000|date:'yyyy-MM-dd HH:mm:ss'}}</span>
                        <button class="button button-secondary" ng-if="$ctrl.admin&&v.revision!==$ctrl.view.revision&&v.hash!=='-'&&v.name===$ctrl.name" ng-disabled="$ctrl.busy" ng-click="$ctrl.submit('rollback',v)">回滚到 #{{v.revision}}</button>
                    </div><code>{{v.hash}}</code>
                </div>
            </details>
        </div>
    </section>`,
    controller:['Api','Confirm',function(Api,Confirm){
        const c=this,path='/api/topom/parameters/functions/{xauth}';
        let epoch=0;
        c.actions={publish:'发布',repair:'补发',rollback:'回滚',remove:'移除'};
        c.status={ok:'已确认',rejected:'内核拒绝',unconfirmed:'未确认',stale:'进程或摘要变化',unstable:'拓扑变更中',mismatch:'摘要不符',denied:'权限不足',unknown:'结果未知',not_sent:'未下发',unsupported:'不支持或超限'};
        const own=(m,k)=>m&&Object.prototype.hasOwnProperty.call(m,k)?m[k]:null;
        c.pick=()=>{
            c.managed=own(c.view.targets,c.name);
            const hashes=new Set();
            c.rows=(c.view.nodes||[]).map(n=>{
                const actual=own(n.libraries,c.name),target=c.managed?.groups?.[n.group]||c.managed?.default;
                if(n.status==='ok')hashes.add(actual?.hash||'');
                return {...n,actual,target,mismatch:target&&(actual?.hash||'-')!==target};
            });
            c.different=hashes.size>1;
        };
        c.load=()=>{
            const seq=++epoch;c.busy=true;c.error='';c.selection={};c.all=false;
            const read=(offset,previous)=>Api.request('GET',c.product,path+(offset?'?offset='+offset:'')).then(v=>{
                if(seq!==epoch)return;
                if(previous){
                    if(previous.topology!==v.topology||previous.revision!==v.revision||v.next&&v.next<=offset)throw new Error('拓扑或版本变化，请刷新');
                    v.nodes=previous.nodes.concat(v.nodes);
                }
                if(v.next)return read(v.next,v);
                c.view=v;
                c.names=[...new Set([...Object.keys(v.targets||{}),...(v.nodes||[]).flatMap(n=>Object.keys(n.libraries||{}))])].sort();
                if(!c.name)c.name=c.names[0]||'';
                c.known=c.names.includes(c.name)?c.name:null;
                c.pick();
            });
            return read(0).catch(e=>{if(seq===epoch){c.view=null;c.error=Api.errorMessage(e);}}).finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.submit=(action,version)=>{
            if(c.busy||!c.admin)return;
            const rows=c.rows.filter(n=>!n.index&&(c.all||c.selection[n.group]));
            c.error='';
            if(!/^[A-Za-z0-9_]{1,128}$/.test(c.name)||!rows.length||rows.length>256||rows.some(n=>n.status!=='ok')){
                c.error='请填写有效库名并选择 1 至 256 个可核对的主库。';return;
            }
            const seq=epoch,q={action,name:c.name,topology:c.view.topology,expected_revision:c.view.revision,confirm:action.toUpperCase(),all:c.all,
                nodes:rows.map(n=>({group:n.group,run_id:n.run_id,before:n.actual?.hash||''}))};
            if(action==='publish')q.source=c.source;
            if(version)q.rollback=version.revision;
            c.busy=true;
            return Confirm.open({title:c.actions[action]+'函数库 '+q.name+'？',danger:true,confirmText:'确认'+c.actions[action],
                message:(c.all?'同时更新新组默认目标。':'仅处理所选组。')+(action==='remove'?'删除后相应函数将无法调用。':'加载时会执行库初始化代码。')+'分组操作可能部分成功，请核对各主库和副本的执行结果。',
                details:[version?'回滚到 #'+version.revision:'当前版本 #'+q.expected_revision,...rows.map(n=>'G'+n.group+' · '+n.address+' · '+(n.actual?.hash||'缺失'))]})
                .then(()=>{
                    if(seq!==epoch)return;
                    return Api.request('PUT',c.product,path,q).then(v=>{
                        if(seq!==epoch)return;
                        c.receipt=v;c.source='';return c.load();
                    });
                },angular.noop).catch(e=>{if(seq===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.$onChanges=()=>{c.view=c.receipt=null;c.name=c.source='';c.admin=Api.role(c.product)==='admin';c.load();};
        c.$onDestroy=()=>{epoch++;c.source='';};
    }]
});

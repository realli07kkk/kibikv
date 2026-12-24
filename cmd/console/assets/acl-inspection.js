'use strict';

consoleApp.component('aclInspection',{
    bindings:{product:'<',revision:'<',blocked:'<'},
    template:`
    <section class="panel diag-stack">
        <header class="card-header">
            <div><h2 class="card-title">节点 ACL 核对</h2>
                <p>全量摘要覆盖节点上的所有身份。仅修复对照已发布基线确定的托管差异。</p></div>
            <button class="button button-secondary" ng-disabled="$ctrl.busy||$ctrl.blocked" ng-click="$ctrl.inspect()">巡检 ACL</button>
        </header>
        <p role="alert" class="inline-alert inline-alert--error" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <p ng-if="$ctrl.result" role="status">{{$ctrl.result}}</p>
        <div ng-if="$ctrl.view" class="diag-stack">
            <span>版本 #{{$ctrl.view.revision}} · 全量摘要 {{$ctrl.view.distinct}} 种 · {{$ctrl.view.at*1000 | date:'yyyy-MM-dd HH:mm:ss'}}</span>
            <p class="form-hint" ng-if="!$ctrl.view.baseline">没有对应基线。确认托管配置后重新同步当前版本，并核对诊断权限。</p>
            <p class="form-hint" ng-if="$ctrl.view.pending">有未完成的发布，先恢复当前版本。</p>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="ACL 巡检结果">
                    <thead><tr><th>节点</th><th>摘要前缀</th><th>托管状态</th><th>角色 / 成员数</th><th>操作</th></tr></thead>
                    <tbody><tr ng-repeat="n in $ctrl.view.nodes">
                        <td>G{{n.group}} · {{n.address}}</td><td><code>{{n.digest.slice(0,12)||'—'}}</code></td>
                        <td>{{n.drift?'有差异':$ctrl.labels[n.status]||n.status}}<span ng-if="n.missing"> · 缺失 {{n.missing}}</span></td>
                        <td><div ng-repeat="r in n.roles">{{r.name}} · {{r.missing?'缺失':r.members}}</div></td>
                        <td><button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.log(n)">拒绝日志</button>
                            <button class="button button-danger" ng-if="n.drift && n.status==='ok' && $ctrl.view.baseline"
                                ng-disabled="$ctrl.busy||$ctrl.blocked||$ctrl.view.pending||$ctrl.revision!==$ctrl.view.revision" ng-click="$ctrl.repair(n)">修复此节点</button></td>
                    </tr></tbody>
                </table>
            </div>
            <section ng-if="$ctrl.logs">
                <h3>拒绝日志 · {{$ctrl.address}}</h3>
                <p class="form-hint">最近 32 条聚合记录，不显示用户名、键、频道和连接详情。</p>
                <p ng-if="!$ctrl.logs.length">没有拒绝记录。</p>
                <p ng-repeat="entry in $ctrl.logs">{{entry.at_ms | date:'yyyy-MM-dd HH:mm:ss'}} · {{entry.reason}} · {{entry.context}} · {{entry.count}} 次</p>
            </section>
        </div>
    </section>`,
    controller:['Api','Confirm',function(Api,Confirm){
        const c=this, path='/api/topom/acl/';
        let epoch=0;
        c.labels={ok:'与基线一致',unmanaged:'无托管对象',denied:'权限不足',unsupported:'节点不支持',no_baseline:'无基线',changed:'采集中发生变更',role_mismatch:'角色不符'};
        function request(endpoint,body,accept){
            const id=++epoch;
            c.busy=true;c.logs=null;c.error='';c.result='';
            return Api.request(body?'PUT':'GET',c.product,path+endpoint,body)
                .then(v=>{if(id===epoch)return accept(v);})
                .catch(e=>{if(id===epoch)c.error=Api.errorMessage(e)+'。请重新核对节点。';})
                .finally(()=>{if(id===epoch)c.busy=false;});
        }
        c.inspect=message=>request('inspect/{xauth}',undefined,v=>{c.view=v;c.result=message||'';});
        c.log=n=>request('log/{xauth}?group='+n.group+'&index='+n.index,undefined,v=>{c.address=n.address;c.logs=v;});
        c.repair=n=>{
            const id=epoch, v=c.view;
            c.busy=true;
            Confirm.open({title:'修复该节点的托管 ACL？',message:'将重放已发布版本的全部托管角色和用户，可能影响已连接的客户端。不会清理额外身份。',details:[n.address,'版本 #'+v.revision,'缺失 '+n.missing+' 项'],danger:true,confirmText:'确认修复'})
                .then(()=>{
                    if(id!==epoch)return;
                    const body={group:n.group,index:n.index,expected_revision:v.revision,topology:v.topology,run_id:n.run_id,digest:n.digest,confirm:'REPAIR'};
                    return request('repair/{xauth}',body,()=>c.inspect('已回读核对 '+n.address+' 的托管 ACL。'));
                },()=>{if(id===epoch)c.busy=false;});
        };
        c.$onChanges=changed=>{
            if(changed.product||changed.revision){epoch++;c.view=c.logs=null;c.busy=false;c.error=c.result='';}
        };
        c.$onDestroy=()=>{epoch++;};
    }]
});

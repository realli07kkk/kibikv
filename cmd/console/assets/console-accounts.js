'use strict';

consoleApp.component('consoleAccounts', {
    bindings:{products:'<'},
    template:`
    <div class="diag-stack">
        <section class="card">
            <header class="card-header"><div><h2 class="card-title">管理账号 · 版本 #{{$ctrl.view.revision || 0}}</h2>
                <p>全局管理员可分配权限。共享集群按 ID 授权，单机集群按名称授权。修改后该账号需要重新登录。</p></div>
                <button class="button button-primary" ng-if="!$ctrl.draft" ng-click="$ctrl.edit()" ng-disabled="$ctrl.busy || !$ctrl.view">新增账号</button>
            </header>
            <p class="inline-alert inline-alert--error" ng-if="$ctrl.error" role="alert">{{$ctrl.error}}</p>
            <form name="edit" class="diag-stack" ng-if="$ctrl.draft" ng-submit="edit.$valid && $ctrl.save()">
                <div class="diag-controls">
                    <label class="form-label">账号名<input class="form-control" ng-model="$ctrl.draft.name" ng-disabled="$ctrl.existing"
                        maxlength="64" required ng-pattern="/^[A-Za-z][A-Za-z0-9_.-]*$/" autocomplete="off"></label>
                    <label class="form-label">新密码<input class="form-control" ng-model="$ctrl.password" type="password"
                        ng-required="!$ctrl.existing" ng-trim="false" autocomplete="new-password" maxlength="256"></label>
                    <label><input type="checkbox" ng-model="$ctrl.draft.disabled"> 停用账号</label>
                </div>
                <p class="form-hint">密码为 12 至 256 字节。编辑账号时留空可保留原密码。账号名以字母开头，允许数字、点、下划线和连字符。</p>
                <datalist id="console-scope"><option value="*">所有单机集群</option><option ng-repeat="product in $ctrl.products" ng-if="!$ctrl.view.managed[product]" value="{{product}}"></option></datalist>
                <div class="diag-controls" ng-repeat="g in $ctrl.grants track by $index">
                    <label class="form-label" ng-if="$ctrl.view.managed">共享集群<select class="form-control" aria-label="共享集群" ng-model="g.cluster" ng-options="id as name for (name,id) in $ctrl.view.managed" ng-change="g.product=g.cluster || ''"><option value="">手动填写</option></select></label>
                    <label class="form-label">授权范围<input ng-change="g.cluster=null" class="form-control" list="console-scope" required maxlength="96" ng-model="g.product" placeholder="单机名称或 cluster:UUID"></label>
                    <label class="form-label">角色<select class="form-control" aria-label="角色" required ng-model="g.role" ng-options="key as val for (key,val) in $ctrl.roles"></select></label>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.grants.splice($index,1)" ng-disabled="$ctrl.grants.length===1">移除此项</button>
                </div>
                <p class="form-hint">从共享集群列表选择名称会填入 cluster:UUID。名称和 * 仅适用于单机集群。只读人员可查看拓扑、指标和诊断。运维人员可管理告警与治理策略。DBA 负责拓扑、迁移和恢复。审计人员可查询日志。管理员另有 ACL 与系统配置权限。</p>
                <div class="diag-controls">
                    <button class="button button-secondary" type="button" ng-click="$ctrl.grants.push({product:'',role:'reader'})" ng-disabled="$ctrl.grants.length>=128">增加授权</button>
                    <button class="button button-primary" ng-disabled="$ctrl.busy || edit.$invalid">保存授权</button>
                    <button class="button button-secondary" type="button" ng-click="$ctrl.cancel()" ng-disabled="$ctrl.busy">取消编辑</button>
                </div>
            </form>
            <div class="diag-scroll" ng-if="!$ctrl.draft">
                <table class="diag-table" aria-label="管理账号列表"><thead><tr><th>账号</th><th>授权范围 / 角色</th><th>状态</th><th>操作</th></tr></thead>
                    <tbody><tr ng-repeat="a in $ctrl.view.accounts track by a.name">
                        <td>{{a.name}}</td><td><div ng-repeat="(product,role) in a.grants">{{product}} · {{$ctrl.roles[role]}}</div></td>
                        <td>{{a.disabled?'停用':'正常'}}</td>
                        <td><button class="button button-secondary" ng-click="$ctrl.edit(a)" ng-disabled="$ctrl.busy">编辑</button>
                            <button class="button button-secondary" ng-click="$ctrl.remove(a)" ng-disabled="$ctrl.busy">删除</button></td>
                    </tr></tbody>
                </table>
            </div>
        </section>
        <section class="card"><header class="card-header"><h2 class="card-title">最近登录与账号操作</h2>
            <button class="button button-secondary" ng-click="$ctrl.refresh()" ng-disabled="$ctrl.busy">刷新日志</button></header>
            <p class="form-hint" ng-if="$ctrl.log.incomplete || $ctrl.logError">日志暂时不可用或不完整。</p>
            <div class="diag-scroll"><table class="diag-table" aria-label="账号日志"><thead><tr><th>时间</th><th>账号 / 来源</th><th>操作</th><th>结果</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.log.records track by r.id"><td>{{r.at_ms | date:'yyyy-MM-dd HH:mm:ss'}}</td><td>{{r.user}} · {{r.ip}}</td>
                    <td>{{r.operation}}<details ng-if="r.before"><summary>变更摘要</summary><div>{{r.before}}</div><div>{{r.after}}</div></details></td><td>{{r.code}}</td>
                </tr></tbody></table></div>
        </section>
    </div>`,
    controller:['Api','Confirm','$window',function(Api,Confirm,win){
        const c=this;
        const path='/console/accounts';
        let alive=true;
        c.roles={admin:'管理员',operator:'运维人员',reader:'只读人员',auditor:'审计人员',dba:'DBA'};
        c.refresh=()=>Api.request('GET','','/console/audit?limit=30').then(v=>{
            if (alive) { c.log=v; c.logError=false; }
        }).catch(()=>{ if (alive) c.logError=true; });
        c.$onInit=()=>{
            c.busy=true;
            c.refresh();
            return Api.request('GET','',path).then(v=>{ if (alive) c.view=v; })
                .catch(e=>{ if (alive) c.error=Api.errorMessage(e); }).finally(()=>{ c.busy=false; });
        };
        c.edit=a=>{
            c.existing=!!a;
            c.error=c.password='';
            c.draft={name:a?.name || '',disabled:!!a?.disabled};
            c.grants=a ? Object.entries(a.grants).map(([product,role])=>({product,role,cluster:Object.values(c.view.managed || {}).includes(product)?product:null})) : [{product:'',role:'reader'}];
        };
        c.cancel=()=>{ c.draft=null; c.password=c.error=''; };
        c.$onDestroy=()=>{ alive=false; c.cancel(); };
        const change=(operation,account)=>{
            const remove=operation==='delete';
            c.busy=true;
            return Confirm.open({title:(remove?'删除账号 ':'更新账号 ')+account.name+'？',
                message:'该账号已登录的会话将失效。请核对所有集群和角色。',details:account,danger:true,confirmText:'确认变更'
            }).then(()=>{
                if (!alive) return;
                const body={account,operation,expected_revision:c.view.revision};
                if (!remove && c.password) body.password=c.password;
                c.password='';
                return Api.request('PUT','',path,body).then(v=>{
                    if (account.name===Api.account.name) { win.location.reload(); return; }
                    if (alive) { c.view=v; c.cancel(); c.refresh(); }
                }).catch(e=>{ if (alive) c.error=Api.errorMessage(e); });
            },angular.noop).finally(()=>{ c.busy=false; });
        };
        c.remove=a=>change('delete',{name:a.name});
        c.save=()=>{
            const grants=Object.fromEntries(c.grants.map(v=>[v.product,v.role]));
            if (Object.keys(grants).length!==c.grants.length) { c.error='同一范围只能配置一个角色。'; return; }
            if (!c.existing && c.view.accounts.some(a=>a.name===c.draft.name)) { c.error='账号已存在。'; return; }
            if (c.password) {
                const size=new TextEncoder().encode(c.password).length;
                if (size<12 || size>256) { c.error='密码长度应为 12 至 256 字节。'; return; }
            }
            return change('save',{...c.draft,grants});
        };
    }]
});

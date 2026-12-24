'use strict';

consoleApp.component('authGuardPanel', {
    bindings:{product:'<'},
    template:`
    <div class="diag-stack">
        <section class="card">
            <header class="card-header"><div><h2 class="card-title">AUTH 防暴破</h2>
                <p>每台 Proxy 独立统计直连 IP。NAT 或负载均衡器后的多个客户端可能共用一把锁。页面不记录密码。</p></div>
                <button class="button button-secondary" ng-click="$ctrl.load(1)" ng-disabled="$ctrl.busy">刷新状态</button>
            </header>
            <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
            <p ng-if="$ctrl.message" role="status" class="inline-alert inline-alert--info">{{$ctrl.message}}</p>
            <p ng-if="$ctrl.unavailable" class="inline-alert inline-alert--warning">部分节点未响应或版本不支持，以下信息可能不完整。</p>
            <div class="diag-scroll"><table class="diag-table" aria-label="认证保护状态">
                <thead><tr><th>Proxy</th><th>状态</th><th>阈值 / 锁定时间</th><th>跟踪 / 锁定 IP</th><th>失败 / 触发</th><th>锁定表满次数</th><th>自动 / 手动解锁</th></tr></thead>
                <tbody><tr ng-repeat="s in $ctrl.nodes track by s.token">
                    <td>{{s.address}}</td><td>{{$ctrl.states[s.status]}}</td>
                    <td>{{s.enabled ? s.max_failures+' 次 / '+s.duration_ms/1000+' 秒' : '—'}}</td>
                    <td>{{s.enabled ? s.tracked_ips+' / '+s.locked_ips : '—'}}</td>
                    <td>{{s.enabled ? s.failures+' / '+s.locks : '—'}}</td>
                    <td>{{s.enabled && s.saturated != null ? s.saturated : '—'}}</td>
                    <td>{{s.enabled ? s.unlocks+' / '+(s.manual_unlocks || 0) : '—'}}</td>
                </tr></tbody>
            </table></div>
            <p class="form-hint">Proxy 通过 session_auth_bruteforce_enabled 开启保护。全部 4096 个来源都锁定时暂时拒绝新来源认证。查看来源并手动解锁还需启用 session_auth_bruteforce_admin，修改配置后重启生效。</p>
        </section>
        <section class="card" ng-if="$ctrl.managed">
            <header class="card-header"><h2 class="card-title">来源明细</h2></header>
            <form class="diag-controls" ng-submit="$ctrl.load(1)">
                <label class="form-label">精确 IP<input class="form-control" ng-model="$ctrl.ip" placeholder="IPv4 或 IPv6"></label>
                <label><input type="checkbox" ng-model="$ctrl.locked"> 仅看锁定</label>
                <button class="button button-primary" ng-disabled="$ctrl.busy">查询来源</button>
                <button class="button button-secondary" type="button" ng-click="$ctrl.load($ctrl.page-1)" ng-disabled="$ctrl.busy || $ctrl.page===1">上一页</button>
                <span>第 {{$ctrl.page}} 页，每节点最多 50 条</span>
                <button class="button button-secondary" type="button" ng-click="$ctrl.load($ctrl.page+1)" ng-disabled="$ctrl.busy || !$ctrl.more">下一页</button>
            </form>
            <p ng-if="!$ctrl.rows.length" class="form-hint">可管理的节点上没有匹配的来源。</p>
            <div class="diag-scroll" ng-if="$ctrl.rows.length"><table class="diag-table" aria-label="认证来源明细">
                <thead><tr><th>Proxy</th><th>来源 IP</th><th>连续失败</th><th>状态</th><th>到期时间</th><th>操作</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.rows">
                    <td>{{r.node.address}}</td><td>{{r.ip}}</td><td>{{r.failures}}</td><td>{{r.lock_id ? '已锁定' : '计数中'}}</td>
                    <td>{{$ctrl.date(r.until_ms)}}</td><td>
                        <button type="button" ng-if="r.lock_id" class="button button-secondary" ng-click="$ctrl.unlock(r)" ng-disabled="$ctrl.busy">手动解锁</button>
                    </td>
                </tr></tbody>
            </table></div>
        </section>
    </div>`,
    controller:['Api','Confirm',function(Api,Confirm) {
        const c=this;
        let epoch=0;
        const path='/api/topom/auth-guard/{xauth}';
        c.date=ms=>new Date(ms).toLocaleString();
        c.states={ready:'管理已开启',summary:'仅汇总',disabled:'未开启',unavailable:'未响应'};
        c.load=(page,message)=>{
            const id=++epoch;
            c.busy=true;
            c.error='';
            c.message=message || '';
            const params=new URLSearchParams({page,locked:c.locked,ip:c.ip || ''});
            return Api.request('GET',c.product,path+'?'+params).then(nodes=>{
                if (id!==epoch) return;
                c.nodes=nodes;
                c.page=page;
                c.unavailable=nodes.some(x=>x.status==='unavailable');
                c.managed=nodes.some(x=>x.managed);
                c.more=nodes.some(x=>x.matched>page*50);
                c.rows=nodes.flatMap(node=>(node.rows || []).map(r=>({...r,node})));
            }).catch(e=>{ if (id===epoch) c.error=Api.errorMessage(e); })
              .finally(()=>{ if (id===epoch) c.busy=false; });
        };
        c.unlock=r=>{
            const id=epoch;
            const body={token:r.node.token,boot:r.node.boot,lock_id:r.lock_id,ip:r.ip,confirm:true};
            c.busy=true;
            c.message=c.error='';
            Confirm.open({title:'解除此来源的认证锁定？',message:r.node.address+' · '+r.ip+'。该来源下所有客户端将可再次认证，其他节点保持不变。',
                details:{连续失败:r.failures,原定到期:c.date(r.until_ms)},danger:true,confirmText:'确认解锁'}).then(()=>{
                if (epoch!==id) return;
                return Api.request('PUT',c.product,path,body).then(()=>{
                    if (epoch===id) return c.load(1,'已解锁 '+r.node.address+' 上的 '+r.ip+'。');
                }).catch(e=>{ if (id===epoch) { c.error=Api.errorMessage(e)+'，请刷新状态后核对。'; c.busy=false; } });
            },()=>{ if (epoch===id) c.busy=false; });
        };
        c.$onChanges=()=>{
            c.ip='';
            c.nodes=c.rows=[];
            c.managed=false;
            c.locked=true;
            c.load(1);
        };
        c.$onDestroy=()=>{epoch++;};
    }]
});

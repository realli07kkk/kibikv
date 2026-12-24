'use strict';

consoleApp.component('tlsPanel', {
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack">
        <header class="card-header">
            <div><h2 class="card-title">入口证书</h2>
                <p>显示 Console 直接监听、Core 和已登记 Proxy 的客户端和管理入口。外部网关证书需在网关核对。</p>
            </div>
            <button class="button button-secondary" type="button" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy">重新读取证书</button>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <loading-skeleton ng-if="$ctrl.busy"></loading-skeleton>
        <div ng-if="$ctrl.rows">
            <p class="form-hint">Console 访问 Core 使用 {{$ctrl.scheme}}。有效期按浏览器时间计算，证书将在 30 天内到期时提示。</p>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="入口证书状态">
                    <thead><tr><th>入口</th><th>认证</th><th>到期时间</th><th>剩余有效期</th><th>SHA-256 指纹</th></tr></thead>
                    <tbody>
                        <tr ng-repeat="r in $ctrl.rows track by $index">
                            <td>{{r.name}}</td>
                            <td>{{r.tls ? (r.tls.mutual?'双向 TLS':'单向 TLS') : '未启用或未上报'}}</td>
                            <td>{{r.tls ? (r.tls.expires_at_ms | date:'yyyy-MM-dd HH:mm:ss') : '—'}}</td>
                            <td><status-tag ng-if="r.tls" status="r.tone" label="{{r.label}}"></status-tag><span ng-if="!r.tls">—</span></td>
                            <td><details ng-if="r.tls"><summary>{{r.tls.sha256.slice(0,12)}}…</summary>
                                <code style="overflow-wrap:anywhere;white-space:normal;display:block;max-width:32ch">{{r.tls.sha256}}</code>
                            </details></td>
                        </tr>
                    </tbody>
                </table>
            </div>
            <p class="form-hint">轮换证书请更新节点上的证书文件，重启对应进程，确认 Proxy 重新上线后再核对指纹。私钥仅由节点读取。</p>
        </div>
    </section>
    <peer-tls-panel ng-if="$ctrl.rows && $ctrl.canReadPeers" product="$ctrl.product" proxies="$ctrl.proxies"></peer-tls-panel>`,
    controller:['Api','$q',function(Api,$q){
        const c=this;
        let seq=0;
        c.$onChanges=()=>{ if(c.product) c.load(); };
        c.$onDestroy=()=>{ seq++; };
        c.load=()=>{
            const current=++seq;
            c.busy=true;
            c.error='';
            c.rows=null;
            return $q.all([Api.request('GET','','/console/tls'), Api.request('GET',c.product,'/topom')])
                .then(([consoleInfo,overview])=>{
                    if (seq!==current) return;
                    const now=Date.now();
                    const row=(name,tls)=>{
                        if (!tls?.expires_at_ms || !tls.sha256) return {name};
                        const left=Math.ceil((tls.expires_at_ms-now)/86400000);
                        return {name,tls,tone:left<=0?'error':left<=30?'warning':'success',
                            label:left<=0?'已过期':(left<=30?'即将到期 · ':'')+left+' 天'};
                    };
                    c.scheme=consoleInfo.dashboard_https?'HTTPS':'HTTP';
                    c.canReadPeers=['admin','dba','operator'].includes(Api.role(c.product));
                    c.proxies=(overview.stats?.proxy?.models||[]).filter(p=>p.token);
                    c.rows=[row('Console',consoleInfo.listener),row('Core · '+(overview.model?.admin_addr||'—'),overview.model?.tls),
                        ...(overview.stats?.proxy?.models||[]).flatMap(p=>[
                            row('Proxy · '+p.proxy_addr,p.tls),row('Proxy 管理 · '+p.admin_addr,p.admin_tls)
                        ])];
                }).catch(e=>{ if(seq===current)c.error=Api.errorMessage(e); })
                .finally(()=>{ if(seq===current)c.busy=false; });
        };
    }]
});

consoleApp.component('peerTlsPanel',{
    bindings:{product:'<',proxies:'<'},
    template:`
    <section class="card diag-stack" aria-label="后端 TLS">
        <header class="card-header">
            <div><h2 class="card-title">后端 TLS</h2>
            <p>按进程核对外连证书。信任文件与私钥仅由本机读取。启用、停用或修改路径后仍需重启。</p></div>
            <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">刷新外连配置</button>
        </header>
        <label class="form-label">调用进程<select class="form-control" ng-disabled="$ctrl.busy" ng-model="$ctrl.token" ng-change="$ctrl.load()">
            <option value="">Core</option>
            <option ng-repeat="p in $ctrl.proxies" ng-value="p.token">Proxy · {{p.proxy_addr}}</option>
        </select></label>
        <p ng-if="$ctrl.error" class="inline-alert inline-alert--error" role="alert">{{$ctrl.error}}</p>
        <div ng-if="$ctrl.view" class="diag-scroll">
            <table class="diag-table" aria-label="外连信任配置">
                <thead><tr><th>链路</th><th>认证</th><th>信任库</th><th>客户端证书</th><th>剩余时间</th><th>检查</th></tr></thead>
                <tbody><tr ng-repeat="p in $ctrl.view.profiles">
                    <td>{{$ctrl.scopes[p.scope]}}</td>
                    <td>{{p.enabled?(p.client.mutual?'双向 TLS':'单向 TLS'):'关闭'}}</td>
                    <td><details ng-if="p.enabled"><summary>{{p.trust==='system'?'系统根':p.trust.slice(0,12)+'…'}}</summary><code>{{p.trust}}</code></details></td>
                    <td><details ng-if="p.client.mutual"><summary>{{p.client.sha256.slice(0,12)}}…</summary><code>{{p.client.sha256}}</code></details></td>
                    <td>{{$ctrl.expiry(p.client)}}</td>
                    <td><button class="button button-secondary" ng-if="$ctrl.admin&&p.enabled" ng-disabled="$ctrl.busy" ng-click="$ctrl.check(p)">验证{{$ctrl.scopes[p.scope]}}</button></td>
                </tr></tbody>
            </table>
        </div>
        <section class="diag-stack" ng-if="$ctrl.view.candidate">
            <h3>候选证书 · {{$ctrl.scopes[$ctrl.view.candidate.scope]}}</h3>
            <p>信任库 <code>{{$ctrl.view.candidate.trust}}</code></p>
            <p ng-if="$ctrl.view.candidate.client.mutual">客户端 <code>{{$ctrl.view.candidate.client.sha256}}</code> · {{$ctrl.expiry($ctrl.view.candidate.client)}}</p>
            <div class="diag-scroll"><table class="diag-table" aria-label="对端握手结果">
                <thead><tr><th>目标</th><th>状态</th><th>协议</th><th>服务端到期</th><th>服务端指纹</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.view.probes">
                    <td>{{r.address}}</td><td>{{$ctrl.status[r.status]||r.status}}</td><td>{{r.protocol||'—'}}</td>
                    <td>{{$ctrl.expiry(r.server)}}</td>
                    <td><details ng-if="r.server"><summary>{{r.server.sha256.slice(0,12)}}…</summary><code>{{r.server.sha256}}</code></details></td>
                </tr></tbody>
            </table></div>
            <p role="status" ng-if="$ctrl.view.applied">已重载，新连接使用当前证书。旧连接仍需等待重连。</p>
            <p role="alert" class="inline-alert inline-alert--warning" ng-if="!$ctrl.view.ready">握手未全部通过，进程仍使用原配置。请核对证书与地址。</p>
            <button class="button button-primary" ng-if="$ctrl.view.ready&&!$ctrl.view.applied&&$ctrl.admin" ng-disabled="$ctrl.busy" ng-click="$ctrl.apply()">重载这条链路</button>
        </section>
    </section>`,
    controller:['Api','Confirm',function(Api,Confirm){
        const c=this;
        let epoch=0;
        c.scopes={backend:'Valkey 后端',sentinel:'Sentinel',mirror:'镜像'};
        c.status={ok:'验证通过',unreachable:'无法握手',protocol:'未确认服务端接受连接',hostname:'地址不匹配',untrusted:'证书链或有效期异常'};
        c.expiry=x=>{
            if(!x?.expires_at_ms)return '—';
            const days=Math.ceil((x.expires_at_ms-c.now)/86400000);
            return (days<=0?'已过期':(days<=30?'即将到期 · ':'')+days+' 天')+' · '+new Date(x.expires_at_ms).toLocaleDateString();
        };
        c.request=(body,confirm)=>{
            const id=++epoch,url='/api/topom/parameters/tls/{xauth}'+(c.token?'?proxy='+Api.segment(c.token):'');
            c.busy=true;c.error='';
            const call=()=>{
                if(id!==epoch)return;
                return Api.request(body?'PUT':'GET',c.product,url,body).then(v=>{
                    if(id!==epoch)return;
                    c.now=Date.now();c.view=v;
                });
            };
            return (confirm?Confirm.open(confirm).then(call,angular.noop):call()).catch(e=>{
                if(id===epoch){c.error=Api.errorMessage(e);c.view=null;}
            }).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.load=()=>{c.view=null;return c.request();};
        c.check=p=>{c.before=p.generation;return c.request({action:'probe',scope:p.scope,before:c.before});};
        c.apply=()=>{
            const v=c.view,scope=v.candidate.scope;
            const target=c.proxies.find(p=>p.token===c.token);
            return c.request({action:'reload',scope,before:c.before,checked_at:v.checked_at,proof:v.proof,confirm:'RELOAD'},
                {title:'重载'+c.scopes[scope]+'证书？',message:'将重新验证所有目标。仅对本进程新建的连接生效，已有连接不会断开。',
                    details:[target?'Proxy · '+target.proxy_addr:'Core',v.candidate.trust,v.candidate.client?.sha256||'单向 TLS'],danger:true,confirmText:'确认重载'});
        };
        c.$onChanges=()=>{c.token='';c.admin=Api.role(c.product)==='admin';c.load();};
        c.$onDestroy=()=>{epoch++;};
    }]
});

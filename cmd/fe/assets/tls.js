'use strict';

dashboard.component('tlsPanel', {
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack">
        <header class="card-header">
            <div><h2 class="card-title">入口证书</h2>
                <p>显示 FE 直接监听、Dashboard 和已登记 Proxy 的客户端和管理入口。外部网关证书需在网关核对。</p>
            </div>
            <button class="button button-secondary" type="button" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy">重新读取证书</button>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <loading-skeleton ng-if="$ctrl.busy"></loading-skeleton>
        <div ng-if="$ctrl.rows">
            <p class="form-hint">FE 访问 Dashboard 使用 {{$ctrl.scheme}}。有效期按浏览器时间计算，证书将在 30 天内到期时提示。</p>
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
    </section>`,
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
                .then(([fe,overview])=>{
                    if (seq!==current) return;
                    const now=Date.now();
                    const row=(name,tls)=>{
                        if (!tls?.expires_at_ms || !tls.sha256) return {name};
                        const left=Math.ceil((tls.expires_at_ms-now)/86400000);
                        return {name,tls,tone:left<=0?'error':left<=30?'warning':'success',
                            label:left<=0?'已过期':(left<=30?'即将到期 · ':'')+left+' 天'};
                    };
                    c.scheme=fe.dashboard_https?'HTTPS':'HTTP';
                    c.rows=[row('FE',fe.listener),row('Dashboard · '+(overview.model?.admin_addr||'—'),overview.model?.tls),
                        ...(overview.stats?.proxy?.models||[]).flatMap(p=>[
                            row('Proxy · '+p.proxy_addr,p.tls),row('Proxy 管理 · '+p.admin_addr,p.admin_tls)
                        ])];
                }).catch(e=>{ if(seq===current)c.error=Api.errorMessage(e); })
                .finally(()=>{ if(seq===current)c.busy=false; });
        };
    }]
});

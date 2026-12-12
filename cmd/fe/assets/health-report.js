'use strict';

dashboard.component('healthReport', {
    bindings:{product:'<'},
    template:`
    <div class="diag-stack" aria-label="健康诊断报告">
        <section class="card diag-stack">
            <header class="card-header">
                <div>
                    <h2 class="card-title">实例健康诊断
                        <status-tag ng-if="$ctrl.view" status="$ctrl.tone[$ctrl.view.level]" label="{{$ctrl.levels[$ctrl.view.level]}}"></status-tag>
                    </h2>
                    <p ng-if="$ctrl.view">{{$ctrl.view.product}} · {{$ctrl.view.at * 1000 | date:'yyyy-MM-dd HH:mm:ss'}} 生成 · 拓扑 {{$ctrl.view.topology | limitTo:12}}</p>
                    <p>只读取已有采样。报告中的建议需要结合业务阈值判断，生成报告不会执行修复操作。</p>
                </div>
                <div class="card-actions">
                    <button class="button button-secondary" ng-disabled="$ctrl.busy || !$ctrl.view" ng-click="$ctrl.save()">导出报告 JSON</button>
                    <button class="button button-primary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">重新诊断</button>
                </div>
            </header>
            <loading-skeleton ng-if="$ctrl.busy"></loading-skeleton>
            <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
            <div class="diag-stack" ng-if="$ctrl.view">
                <div class="diag-outcomes">
                    <span ng-repeat="key in $ctrl.order"><status-tag status="$ctrl.tone[key]" label="{{$ctrl.levels[key]}} · {{$ctrl.view.totals[key] || 0}}"></status-tag></span>
                </div>
                <div class="diag-outcomes">
                    <span>Proxy 样本 <strong>{{$ctrl.c.proxy_samples}} / {{$ctrl.c.proxies}}</strong></span>
                    <span>Server 样本 <strong>{{$ctrl.c.server_samples}} / {{$ctrl.c.servers}}</strong></span>
                    <span>主节点样本 <strong>{{$ctrl.c.primary_samples}} / {{$ctrl.c.groups}}</strong></span>
                    <span>有效归属 <strong>{{$ctrl.c.assigned}} / 1024 槽</strong></span>
                    <span>队列 <strong>{{$ctrl.c.pending}} 槽</strong></span>
                </div>
                <p class="form-hint">节点样本须在 {{$ctrl.c.fresh_seconds}} 秒内。{{$ctrl.c.latency}} 台 Proxy 有延迟样本。扩展快照{{$ctrl.sources[$ctrl.c.snapshot_state]}}
                    <span ng-if="$ctrl.c.snapshot_at"> · {{$ctrl.c.snapshot_at * 1000 | date:'MM-dd HH:mm:ss'}}</span>。未覆盖的指标无法判断。</p>
                <p class="inline-alert inline-alert--warning" role="status" ng-if="$ctrl.view.totals.unknown || $ctrl.view.omitted">请先核对采集范围。共 {{$ctrl.view.totals.unknown || 0}} 项无法判断，另有 {{$ctrl.view.omitted || 0}} 条因数量上限未列出。</p>
            </div>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view">
            <header class="card-header">
                <div><h2 class="card-title">发现与建议</h2><p>按风险优先级排列。可在下方按资源地址、分组或键指纹筛选。</p></div>
                <div class="diag-controls">
                    <label class="form-label">风险等级<select class="form-control" ng-model="$ctrl.level" ng-change="$ctrl.filter()">
                        <option value="">全部级别</option><option ng-repeat="k in $ctrl.order" value="{{k}}">{{$ctrl.levels[k]}}</option>
                    </select></label>
                    <label class="form-label">资源筛选<input type="search" class="form-control" ng-model="$ctrl.term" ng-change="$ctrl.filter()"></label>
                </div>
            </header>
            <p class="form-hint" ng-if="!$ctrl.rows.length">{{$ctrl.view.findings.length?'没有匹配的记录。':'在已采集范围内未发现异常。'}}</p>
            <article ng-repeat="f in $ctrl.rows track by $index">
                <div class="diag-outcomes">
                    <status-tag status="$ctrl.tone[f.level]" label="{{$ctrl.levels[f.level]}}"></status-tag>
                    <strong>{{f.area}} · {{f.resource}}</strong>
                </div>
                <p>{{f.evidence}}</p>
                <p class="form-hint">建议　{{f.advice}}</p>
            </article>
        </section>
    </div>`,
    controller:['Api','$window','$scope',function(Api,win,scope){
        const c=this;
        let epoch=0;
        c.levels={critical:'高风险',warning:'需关注',unknown:'证据不足',notice:'提示',ok:'未见异常'};
        c.order=['critical','warning','unknown','notice'];
        c.tone={critical:'error',warning:'warning',unknown:'unknown',notice:'info',ok:'success'};
        c.sources={ready:'可用',disabled:'未启用',missing:'尚无数据',stale:'已过期',changed:'与当前拓扑不一致'};
        c.filter=()=>{
            const q=(c.term||'').trim().toLowerCase();
            c.rows=(c.view?.findings||[]).filter(f=>(!c.level||c.level===f.level)&&(!q||[f.resource,f.area,f.evidence].some(v=>v.toLowerCase().includes(q))));
        };
        c.load=()=>{
            const current=++epoch;
            c.busy=true;
            c.view=c.error=null;
            return Api.request('GET',c.product,'/api/topom/diagnostics/report/{xauth}').then(v=>{
                if (epoch!==current) return;
                c.view=v;
                c.c=v.coverage;
                c.filter();
            }).catch(e=>{ if (epoch===current)c.error=Api.errorMessage(e); })
                .finally(()=>{ if (epoch===current)c.busy=false; });
        };
        c.save=()=>{
            if (!c.view || c.busy) return;
            const a=win.document.createElement('a');
            a.href=win.URL.createObjectURL(new Blob([JSON.stringify(c.view,null,2)],{type:'application/json'}));
            a.download='kibikv-health-'+c.view.at+'.json';
            a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(a.href),1000);
        };
        c.$onChanges=()=>{ c.level=c.term=''; if (c.product)c.load(); };
        c.$onDestroy=()=>{ epoch++; };
        scope.$on('cluster:refreshRequested',(e,x)=>{ if(x?.product===c.product&&!c.busy)c.load(); });
    }]
});

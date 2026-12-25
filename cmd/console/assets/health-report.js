'use strict';

consoleApp.component('healthReport', {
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
                    <button class="button button-secondary" ng-disabled="$ctrl.busy || !$ctrl.view" ng-click="$ctrl.preview()">预览脱敏诊断包</button>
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
                    <span>主库样本 <strong>{{$ctrl.c.primary_samples}} / {{$ctrl.c.groups}}</strong></span>
                    <span>已有效分配 <strong>{{$ctrl.c.assigned}} / 1024 个 slot</strong></span>
                    <span>队列 <strong>{{$ctrl.c.pending}} 个 slot</strong></span>
                </div>
                <p class="form-hint">节点样本须在 {{$ctrl.c.fresh_seconds}} 秒内。{{$ctrl.c.latency}} 台 Proxy 有延迟样本。扩展快照{{$ctrl.sources[$ctrl.c.snapshot_state]}}
                    <span ng-if="$ctrl.c.snapshot_at"> · {{$ctrl.c.snapshot_at * 1000 | date:'MM-dd HH:mm:ss'}}</span>。未覆盖的指标无法判断。</p>
                <p class="inline-alert inline-alert--warning" role="status" ng-if="$ctrl.view.totals.unknown || $ctrl.view.omitted">请先核对采集范围。共 {{$ctrl.view.totals.unknown || 0}} 项无法判断，另有 {{$ctrl.view.omitted || 0}} 条因数量上限未列出。</p>
            </div>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.bundle" aria-label="脱敏诊断包预览">
            <header class="card-header"><h2 class="card-title">脱敏诊断包</h2>
                <div class="card-actions"><button class="button button-secondary" ng-click="$ctrl.bundle=null">关闭预览</button>
                <button class="button button-primary" ng-click="$ctrl.save(true)">下载脱敏 JSON</button></div>
            </header>
            <p>请核对时间、版本、节点规模和性能统计是否适合分享。仅下载预览中的汇总，不含地址、集群名、原始发现或键。未取得的状态和计数会省略。</p>
            <pre class="report-preview">{{$ctrl.bundle}}</pre>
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
    controller:['Api','$window','$scope','ClusterStore',function(Api,win,scope,store){
        const c=this;
        let epoch=0;
        c.levels={critical:'高风险',warning:'需关注',unknown:'信息不足，无法判断',notice:'提示',ok:'未见异常'};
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
            c.view=c.error=c.bundle=null;
            return Api.request('GET',c.product,'/api/topom/diagnostics/report/{xauth}').then(v=>{
                if (epoch!==current) return;
                c.view=v;
                c.c=v.coverage;
                c.filter();
            }).catch(e=>{ if (epoch===current)c.error=Api.errorMessage(e); })
                .finally(()=>{ if (epoch===current)c.busy=false; });
        };
        c.preview=()=>{
            const v=c.view, m=v.monitor || {}, state=store.state(c.product);
            // 选择固定名称和原始标量，不展开任意响应对象、资源 ID 或未经审阅的文本。
            const pick=(o,names,type='number')=>Object.fromEntries(names.split(' ')
                .filter(k=>typeof o?.[k]===type && (type!=='number'||Number.isFinite(o[k]))).map(k=>[k,o[k]]));
            const includeState=(out,input,key,allowed)=>{
                if (allowed.includes(input?.[key])) out[key]=input[key];
            };
            const coverage=pick(v.coverage,'proxies proxy_samples groups servers server_samples primary_samples assigned pending latency fresh_seconds snapshot_at');
            includeState(coverage,v.coverage,'snapshot_state',Object.keys(c.sources));
            const alerts=pick(m.alerts,'enabled_rules with_channels firing missing evaluated_at dropped record_at');
            includeState(alerts,m.alerts,'status',['disabled','unavailable','storage_error','ready']);
            includeState(alerts,m.alerts,'delivery',['queued','sent','failed','partial','dropped','unknown']);
            const signals={};
            for (const name of ['metrics','logs','traces']) {
                if (m.signals?.[name]) signals[name]=pick(m.signals[name],'attempts failures queued dropped last_success last_failure');
            }
            const engines=[...new Set(state.groups.flatMap(g=>g.servers.map(s=>s.version))
                .filter(v=>typeof v==='string' && /^\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(v)))].sort();
            c.bundle=JSON.stringify({
                format:1, mock:Api.isMock(), at:Number.isSafeInteger(v.at)?v.at:null,
                dashboard_revision:typeof state.version==='string' ? state.version.match(/@([0-9a-f]{40})\b/)?.[1].slice(0,12) || null : null,
                server_versions:engines,
                coverage, collection:{...pick(m,'period_seconds'),...pick(m,'history storage_error','boolean')},
                findings:pick(v.totals,'critical warning unknown notice'), omitted:Number.isInteger(v.omitted)?v.omitted:null,
                features:pick(m.features,'audit backup tasks pitr migration planned_failover','boolean'),
                indicators:pick(m.metrics,'monitor_coverage proxies_online primaries_online replicas_down qps connections error_percent memory_percent lag_bytes slots_migrating backup_missing backup_stale backup_unavailable'),
                events:pick(m.events,'offline recovered primary restart replication acl qps_limit policy slot_queue migration task_result task_failed backup_done backup_failed persistence_done persistence_failed'),
                alerts, signals
            },null,2);
        };
        c.save=redacted=>{
            if (!c.view || c.busy) return;
            const a=win.document.createElement('a');
            a.href=win.URL.createObjectURL(new Blob([redacted?c.bundle:JSON.stringify(c.view,null,2)],{type:'application/json'}));
            const stamp=Number.isSafeInteger(c.view.at)?c.view.at:'unknown';
            a.download=(redacted?'kibikv-redacted-':'kibikv-health-')+stamp+'.json';
            a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(a.href),1000);
        };
        c.$onChanges=()=>{ c.level=c.term=''; if (c.product)c.load(); };
        c.$onDestroy=()=>{ epoch++; };
        scope.$on('cluster:refreshRequested',(e,x)=>{ if(x?.product===c.product&&!c.busy)c.load(); });
    }]
});

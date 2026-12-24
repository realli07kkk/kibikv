'use strict';

consoleApp.component('rdbReport',{
    bindings:{product:'<'},
    template:`
    <section class="panel diag-stack" aria-label="联合分析快照选择">
        <header class="card-header">
            <div><h2 class="card-title">选择快照</h2><p>每组选择一次成功的分析。默认选中最近分析的当前主节点，上传和工作区任务须自行指定所属组。</p></div>
            <div class="card-actions">
                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.reload()">刷新目录</button>
                <button class="button button-secondary" ng-if="$ctrl.catalog.remote" ng-disabled="$ctrl.busy||!$ctrl.canCollect" ng-click="$ctrl.collect()">逐组拉取主库快照</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy||!$ctrl.selected.length" ng-click="$ctrl.report()">生成联合报告</button>
            </div>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <p class="form-hint" ng-if="$ctrl.catalog">当前进程最多保留 {{$ctrl.catalog.retained}} 个任务。各组的正则、过期键设置、分隔符和前缀深度需相同。
            <span ng-if="!$ctrl.catalog.remote">远端拉取未开启，可使用已上传或工作区分析。</span>
            <span ng-if="$ctrl.catalog.remote&&!$ctrl.canCollect">批量拉取需要有主节点且任务保留数足够。</span>
        </p>
        <div class="diag-controls" ng-if="$ctrl.catalog.index_budget">
            <label class="form-hint" ng-if="$ctrl.catalog.remote"><input type="checkbox" ng-model="$ctrl.index" ng-disabled="$ctrl.busy"> 逐组拉取时建立对比索引</label>
            <span>对比索引已用 {{$ctrl.size($ctrl.catalog.index_used)}} / {{$ctrl.size($ctrl.catalog.index_budget)}}</span>
        </div>
        <div class="diag-controls" ng-if="$ctrl.collecting">
            <span role="status">{{$ctrl.collecting}}</span>
            <button class="button button-secondary" ng-click="$ctrl.stop()">停止后续拉取</button>
        </div>
        <div class="diag-scroll" ng-if="$ctrl.rows.length">
            <table class="diag-table" aria-label="按组选择 RDB 分析任务">
                <thead><tr><th>Group</th><th>已完成的分析任务</th><th>快照生成</th><th>开始分析</th><th>来源</th><th>对比索引</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.rows track by r.id">
                    <td>{{r.id}}</td>
                    <td><select class="form-control" ng-attr-aria-label="Group {{r.id}} 快照" ng-disabled="$ctrl.busy" ng-model="r.job" ng-change="$ctrl.update()" ng-options="j as j.label for j in r.jobs track by j.job">
                        <option value="">不计入本次分析</option>
                    </select></td>
                    <td>{{$ctrl.date(r.job.snapshot_at)}}</td><td>{{$ctrl.date(r.job.analyzed_at)}}</td>
                    <td>{{$ctrl.origins[r.job.origin]||'—'}}</td><td>{{$ctrl.indexState[r.job.index_status]||'—'}}</td>
                </tr></tbody>
            </table>
        </div>
        <div class="diag-controls">
            <label class="form-label">补充组号<input class="form-control" type="number" min="1" max="9999" ng-model="$ctrl.extra" placeholder="历史或离线组"></label>
            <button class="button button-secondary" ng-disabled="$ctrl.busy||!$ctrl.extra" ng-click="$ctrl.add()">添加组号</button>
            <span>已选 {{$ctrl.selected.length || 0}} 组</span>
        </div>
    </section>
    <rdb-history ng-if="$ctrl.catalog" product="$ctrl.product" selection="$ctrl.selected" catalog="$ctrl.catalog"></rdb-history>
    <section class="panel diag-stack" ng-if="$ctrl.view" aria-label="RDB 联合报告">
        <header class="card-header">
            <div><h2 class="card-title">联合报告 · {{$ctrl.view.groups.length}} 组</h2><p>各组按文件独立统计，跨组没有全局一致性保证。导出的 JSON 包含键名，请妥善保管。</p></div>
            <button class="button button-secondary" ng-click="$ctrl.download()">导出报告 JSON</button>
        </header>
        <div class="diag-outcomes">
            <span>Key 总数 <b>{{$ctrl.view.keys | number}}</b></span>
            <span>估算内存 <b>{{$ctrl.size($ctrl.view.size)}}</b></span>
            <span>快照时间差 <b>{{$ctrl.view.skew_seconds==null?'未知':$ctrl.view.skew_seconds+' 秒'}}</b></span>
            <span>{{$ctrl.view.all_primaries?'覆盖全部当前主节点':'仅汇总所选文件'}}</span>
        </div>
        <p ng-if="$ctrl.view.missing.length" role="status" class="inline-alert inline-alert--warning">缺少 Group {{$ctrl.view.missing.join('、')}}</p>
        <p ng-if="$ctrl.view.external.length" role="status" class="form-hint">拓扑外 Group {{$ctrl.view.external.join('、')}}</p>
        <p ng-if="$ctrl.view.truncated" role="status" class="inline-alert inline-alert--warning">名称或分组超出预算，部分明细已截断。总量仍包含省略项。</p>
        <p class="form-hint">Top {{$ctrl.view.options.top_n}} · 正则 {{$ctrl.view.options.regex || '无'}} · {{$ctrl.view.options.include_expired?'包含已过期键':'排除已过期键'}} · TTL 以各任务开始解析时刻为准。前缀可嵌套，大小不能跨层求和。</p>
        <div class="diag-scroll">
            <table class="diag-table" aria-label="各组永久键分布"><thead><tr><th>Group</th><th>键数</th><th>永不过期</th><th>估算内存</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.view.groups"><td>{{r.group}}</td><td>{{r.keys|number}}</td><td>{{r.persistent|number}}</td><td>{{$ctrl.size(r.size)}}</td></tr></tbody>
            </table>
        </div>
        <div class="tabs" role="group" aria-label="报告分类">
            <button class="tab-button" ng-repeat="(k,v) in $ctrl.tabs" ng-class="{active:$ctrl.tab===k}" ng-click="$ctrl.tab=k">{{v}}</button>
        </div>
        <div class="diag-scroll" ng-if="$ctrl.tab==='big_keys'||$ctrl.tab==='longest'">
            <table class="diag-table" ng-attr-aria-label="{{$ctrl.tabs[$ctrl.tab]}}"><thead><tr><th>Group</th><th>DB</th><th>Key</th><th>类型</th><th>{{$ctrl.tab==='longest'?'最长子元素字节':'估算内存'}}</th></tr></thead>
                <tbody><tr ng-repeat="e in $ctrl.view[$ctrl.tab]"><td>{{e.group}}</td><td>{{e.db}}</td><td class="mono">{{e.key}}</td><td>{{e.type}}</td><td>{{e.length==null?$ctrl.size(e.size):e.length}}</td></tr></tbody>
            </table>
        </div>
        <div class="diag-scroll" ng-if="$ctrl.tab!=='big_keys'&&$ctrl.tab!=='longest'">
            <table class="diag-table" ng-attr-aria-label="{{$ctrl.tabs[$ctrl.tab]}}"><thead><tr><th>{{$ctrl.tabs[$ctrl.tab]}}</th><th>Key 数量</th><th>估算内存</th></tr></thead>
                <tbody><tr ng-repeat="e in $ctrl.view[$ctrl.tab]"><td>{{$ctrl.tab==='ttl'?$ctrl.buckets[e.name]:e.name}}</td><td>{{e.key_count | number}}</td><td>{{$ctrl.size(e.size)}}</td></tr></tbody>
            </table>
        </div>
        <p class="form-hint" ng-if="!$ctrl.view[$ctrl.tab].length">本分类暂无数据。</p>
    </section>`,
    controller:['Api','Format','Confirm','$timeout','$window',function(Api,Format,Confirm,$timeout,win){
        const c=this;
        let epoch=0;
        c.indexState={ready:'可用',disabled:'已禁用',limit:'预算不足',unavailable:'不可用'};
        c.origins={primary:'当前主节点',manual:'手工指定',changed:'拓扑已变',replica:'副本'};
        c.tabs={big_keys:'大 Key 排名',ttl:'TTL 分布',longest:'最长子元素',prefixes:'前缀内存',types:'类型分布'};
        c.buckets={persistent:'永不过期',expired:'已过期','1h':'1 小时内','1d':'1 小时至 1 天','7d':'1 至 7 天','30d':'7 至 30 天',later:'超过 30 天'};
        c.size=Format.bytes;
        c.date=n=>n?new Date(n*1000).toLocaleString():'—';
        c.tab='big_keys';
        const api=(method,path,data)=>Api.request(method,c.product,'/api/topom/rdb-analysis/'+path,data);
        function row(g,wanted){
            const jobs=c.jobs.filter(j=>!j.group||j.group===g.id);
            const job=wanted!==undefined?jobs.find(x=>x.job===wanted):jobs.find(x=>x.origin==='primary');
            return {...g,jobs,job:job||null};
        }
        c.update=()=>{
            c.error='';c.view=null;
            c.selected=c.rows.filter(r=>r.job).map(r=>({group:r.id,job:r.job.job}));
        };
        c.add=()=>{
            if(!Number.isInteger(c.extra)||c.rows.some(g=>g.id===c.extra)){c.error='请填写未列出的整数 Group ID。';return;}
            c.rows.push(row({id:c.extra}));c.extra=null;c.update();
        };
        c.reload=(wanted,notice='')=>{
            const id=++epoch;
            c.busy=true;c.collecting=c.error='';c.view=null;
            return api('GET','catalog/{xauth}').then(v=>{
                if(id!==epoch)return;
                c.catalog=v;
                c.jobs=(v.jobs||[]).filter(j=>j.status==='done').map(j=>({...j,label:c.date(j.created_at)+' · '+j.source+' · '+j.job.slice(-8)}));
                c.rows=(v.groups||[]).map(g=>row(g,wanted?wanted[g.id]||null:undefined));
                c.canCollect=c.rows.some(g=>g.primary)&&c.rows.filter(g=>g.primary).length<=v.retained;
                c.update();c.error=notice;
            }).catch(e=>{if(id===epoch){c.catalog=null;c.rows=[];c.update();c.error=Api.errorMessage(e);}}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.report=()=>{
            if(new Set(c.selected.map(x=>x.job)).size!==c.selected.length){c.error='同一任务只能归入一个 Group。';return;}
            const id=++epoch;c.busy=true;c.view=null;c.error='';
            return api('POST','aggregate/{xauth}',{jobs:c.selected}).then(v=>{
                if(id===epoch)c.view=v;
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.collect=()=>{
            const id=++epoch,groups=c.rows.filter(g=>g.primary);
            c.busy=true;c.error='';
            const wanted={};
            function next(i){
                if(id!==epoch)return;
                if(i===groups.length)return c.reload(wanted);
                const g=groups[i];
                c.collecting='正在拉取 Group '+g.id+' · '+(i+1)+' / '+groups.length;
                function poll(job){
                    if(id!==epoch)return;
                    return api('GET','{xauth}/'+encodeURIComponent(job)).then(v=>{
                        if(id!==epoch)return;
                        if(v.status==='done'){wanted[g.id]=job;return next(i+1);}
                        if(v.status==='queued'||v.status==='running')return $timeout(()=>poll(job),1500);
                        return c.reload(wanted,'Group '+g.id+' 分析失败，已停止后续拉取。'+(v.error||v.status));
                    });
                }
                return api('PUT','remote-fetch/{xauth}',{server_addr:g.primary,options:{top_n:20,compare:!!c.index}}).then(v=>poll(v.id));
            }
            return Confirm.open({title:'逐组拉取已有 RDB？',message:'将按顺序分析 '+groups.length+' 个主节点的已有文件。可能淘汰旧任务。切换页面会停止后续拉取，已开始的任务继续运行。',details:groups.map(g=>'Group '+g.id+' · '+g.primary),confirmText:'开始拉取'})
                .then(()=>{if(id===epoch){c.view=null;return next(0);}},()=>{if(id===epoch)c.busy=false;})
                .catch(e=>{if(id===epoch)return c.reload(wanted,'批量拉取已停止。'+Api.errorMessage(e));});
        };
        c.stop=()=>c.reload({},'已停止后续拉取。已开始的任务仍可在目录中查看。');
        c.download=()=>{
            const url=win.URL.createObjectURL(new Blob([angular.toJson(c.view,true)],{type:'application/json'}));
            const a=win.document.createElement('a');a.href=url;a.download='rdb-report-'+Date.now()+'.json';a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(url),1000);
        };
        c.$onChanges=()=>{c.index=false;c.catalog=null;c.rows=[];c.extra=null;c.update();c.reload();};
        c.$onDestroy=()=>{epoch++;};
    }]
});

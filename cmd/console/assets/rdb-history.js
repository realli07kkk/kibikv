'use strict';

consoleApp.component('rdbHistory',{
    bindings:{product:'<',selection:'<',catalog:'<'},
    template:`
    <section class="panel diag-stack" aria-label="历史 RDB 对比">
        <header class="card-header">
            <div><h2 class="card-title">历史对比</h2>
                <p>按时间先后在上表选择同一批组，依次加入 2 至 16 组快照。首尾都建有索引时可查看逐键差异。</p>
            </div>
            <div class="card-actions">
                <button class="button button-secondary" ng-disabled="$ctrl.busy||!$ctrl.selection.length||$ctrl.series.length>=16" ng-click="$ctrl.add()">加入当前选择</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy||$ctrl.series.length<2" ng-click="$ctrl.load()">对比历史快照</button>
            </div>
        </header>
        <div class="diag-controls" ng-repeat="p in $ctrl.series track by $index">
            <b>第 {{$index+1}} 期</b><span ng-repeat="s in p track by s.group">G{{s.group}} · {{$ctrl.describe(s)}}</span>
            <button class="text-button" ng-disabled="$ctrl.busy" ng-click="$ctrl.remove($index)">移除此期</button>
        </div>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <div class="diag-stack" ng-if="$ctrl.view">
            <div class="diag-controls">
                <strong>首尾内存变化 {{$ctrl.signed($ctrl.view.change)}} · Key 净增 {{$ctrl.view.key_change | number}}</strong>
                <button class="button button-secondary" ng-click="$ctrl.save()">导出对比 JSON</button>
                <span class="form-hint">报告含键名和来源，请妥善保管。</span>
            </div>
            <p class="inline-alert inline-alert--warning" ng-if="!$ctrl.view.ordered">有快照时间未知、重叠或逆序。按加入顺序计算差异，不推算这些区间的日增长。</p>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="快照内存趋势"><thead><tr><th>期数</th><th>生成时间范围</th><th>Key 总数</th><th>估算内存</th><th>较上期变化</th><th>折算日增长</th></tr></thead>
                    <tbody><tr ng-repeat="p in $ctrl.view.points">
                        <td>{{$index+1}}</td><td>{{$ctrl.date(p.first)}}<span ng-if="p.first!==p.last"> – {{$ctrl.date(p.last)}}</span></td>
                        <td>{{p.keys|number}}</td><td>{{$ctrl.size(p.size)}}
                            <div class="progress-track"><span class="progress-bar" ng-style="{width:(p.size*100/$ctrl.peak)+'%'}"></span></div></td>
                        <td>{{$first?'—':$ctrl.signed(p.change)}}</td><td>{{$ctrl.signed(p.per_day)}}</td>
                    </tr></tbody>
                </table>
            </div>
            <p ng-if="!$ctrl.view.diff" role="status" class="form-hint">首尾缺少完整对比索引，仅展示总量。可重新分析已有文件并勾选建立对比索引。</p>
            <div ng-if="$ctrl.view.diff" class="diag-stack">
                <p class="form-hint">按 DB 和键名匹配首尾两期。两期共有 {{$ctrl.view.diff.shared | number}} 个唯一键，排除 {{$ctrl.view.diff.ambiguous | number}} 个有重复来源的键。类型变化、移动和大小变化可以重叠。只对比大小和类型，不检查值内容。</p>
                <div class="tabs" role="group" aria-label="差异分类">
                    <button class="tab-button" ng-repeat="(k,v) in $ctrl.tabs" ng-class="{active:k===$ctrl.tab}" ng-click="$ctrl.tab=k">{{v}} · {{$ctrl.view.diff[k].count | number}}</button>
                </div>
                <div class="diag-scroll" ng-if="$ctrl.view.diff[$ctrl.tab].count">
                    <table class="diag-table" aria-label="首尾逐键差异"><thead><tr><th>DB</th><th>Key</th><th>基线</th><th>末期</th><th>内存变化</th></tr></thead>
                        <tbody><tr ng-repeat="k in $ctrl.view.diff[$ctrl.tab].top">
                            <td>{{k.db}}</td><td><b ng-if="k.base64">Base64 · </b><b ng-if="k.long">截断及摘要 · </b>{{k.key}}</td>
                            <td>{{$ctrl.value(k.before)}}</td><td>{{$ctrl.value(k.after)}}</td><td>{{$ctrl.signed(k.delta)}}</td>
                        </tr></tbody>
                    </table>
                    <p class="form-hint">各分类按变化绝对值展示前 20 条。</p>
                </div>
                <p ng-if="!$ctrl.view.diff[$ctrl.tab].count" class="form-hint">本分类没有差异。</p>
            </div>
        </div>
    </section>`,
    controller:['Api','Format','$window',function(Api,Format,win){
        const c=this;
        let id=0;
        c.tabs={growth:'增长最快',added:'新增',removed:'消失',shrink:'缩小',moved:'跨组移动',retyped:'类型变化'};
        c.tab='growth';
        c.size=Format.bytes;
        c.date=x=>x?new Date(x*1000).toLocaleString():'未知';
        c.signed=x=>x==null?'—':(x<0?'−':x>0?'+':'')+Format.bytes(Math.round(Math.abs(x)));
        c.value=x=>x?'G'+x.group+' · '+x.type+' · '+Format.bytes(x.size):'—';
        c.describe=s=>{
            const v=c.jobs.get(s.job);
            return v?c.date(v.snapshot_at)+' · '+s.job.slice(-8)+(v.index_status==='ready'?'':' · 无索引'):'任务已失效';
        };
        c.add=()=>{
            const rows=c.selection.slice().sort((x,y)=>x.group-y.group);
            const previous=c.series.at(-1);
            if(new Set(rows.map(x=>x.job)).size!==rows.length){c.error='同一期不可重复使用一个任务。';return;}
            if(previous){
                if(previous.length!==rows.length||rows.some((x,i)=>previous[i].group!==x.group)){c.error='每期需选择相同的 Group。';return;}
                if(rows.every((x,i)=>previous[i].job===x.job)){c.error='当前选择与上期相同，请更换分析任务。';return;}
            }
            c.error='';c.view=null;c.series.push(rows);
        };
        c.remove=i=>{c.error='';c.view=null;c.series.splice(i,1);};
        c.load=()=>{
            const seq=++id;c.busy=true;c.view=null;c.error='';
            return Api.request('POST',c.product,'/api/topom/rdb-analysis/compare/{xauth}',{series:c.series,limit:20}).then(v=>{
                if(seq!==id)return;
                c.view=v;c.tab='growth';c.peak=Math.max(1,...v.points.map(p=>p.size));
            }).catch(e=>{if(seq===id)c.error=Api.errorMessage(e);}).finally(()=>{if(seq===id)c.busy=false;});
        };
        c.save=()=>{
            const url=win.URL.createObjectURL(new Blob([angular.toJson(c.view,true)],{type:'application/json'}));
            const a=win.document.createElement('a');a.href=url;a.download='rdb-comparison-'+Date.now()+'.json';a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(url),1000);
        };
        c.$onChanges=changes=>{
            if(changes.product){id++;c.busy=false;c.series=[];c.view=null;c.error='';}
            if(changes.catalog)c.jobs=new Map((c.catalog.jobs||[]).map(j=>[j.job,j]));
        };
        c.$onDestroy=()=>{id++;};
    }]
});

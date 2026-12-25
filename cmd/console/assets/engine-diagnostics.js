'use strict';

consoleApp.constant('EngineMetricLabels',{
    acl_managed_drift:'托管 ACL 漂移',latest_fork_usec:'最近 fork (μs)',total_forks:'累计 fork 次数',current_cow_size:'当前写时复制 (B)',current_cow_peak:'写时复制峰值 (B)',
    mem_fragmentation_ratio:'内存碎片率',mem_fragmentation_bytes:'额外内存 (B)',allocator_frag_ratio:'分配器碎片率',allocator_frag_bytes:'分配器碎片 (B)',
    active_defrag_running:'主动整理强度',lazyfree_pending_objects:'异步释放待处理对象',used_memory_scripts:'脚本和函数缓存 (B)',used_memory_scripts_eval:'EVAL 缓存 (B)',
    used_memory_vm_eval:'EVAL 虚拟机 (B)',used_memory_vm_functions:'函数虚拟机 (B)',evicted_scripts:'累计淘汰脚本',script_evictions_per_second:'脚本淘汰 / 秒',
    number_of_cached_scripts:'缓存脚本数',number_of_functions:'函数数',number_of_libraries:'函数库数',io_threads_active:'I/O 线程已激活',
    io_threaded_reads_processed:'线程累计读',io_threaded_writes_processed:'线程累计写',io_threaded_poll_processed:'线程累计轮询',io_threaded_accept_processed:'线程累计接入',
    io_threaded_reads_per_second:'线程读 / 秒',io_threaded_writes_per_second:'线程写 / 秒',instantaneous_eventloop_duration_usec:'事件循环耗时 (μs)',
    connected_priority_clients:'优先连接',rejected_priority_connections:'累计拒绝优先连接',rejected_connections:'累计拒绝连接',
    priority_rejections_per_second:'优先连接拒绝 / 秒',eventloop_priority_cycles:'优先事件循环次数',priority_cycles_per_second:'优先事件循环 / 秒',
    repl_compression_ratio:'压缩后 / 压缩前',repl_compression_saved_percent:'复制压缩节省 (%)',repl_compressed_links:'启用压缩的链路',
    repl_compressed_bytes:'复制压缩后 (B)',repl_uncompressed_bytes:'复制压缩前 (B)',repl_backlog_size:'复制积压缓冲区 (B)',repl_backlog_histlen:'复制历史长度 (B)',
    rdb_save_failed:'上次 RDB 保存失败',rdb_bgsave_in_progress:'RDB 保存中',rdb_last_save_time:'最近保存时间',rdb_changes_since_last_save:'保存后变更次数',
    rdb_current_bgsave_time_sec:'本次 RDB 保存 (s)',rdb_last_bgsave_time_sec:'上次 RDB 保存 (s)',rdb_last_cow_size:'上次 RDB 写时复制 (B)',
    aof_enabled:'已启用 AOF',aof_rewrite_in_progress:'AOF 重写中',aof_write_failed:'AOF 写入失败',aof_rewrite_failed:'上次 AOF 重写失败',
    aof_current_rewrite_time_sec:'本次 AOF 重写 (s)',aof_last_rewrite_time_sec:'上次 AOF 重写 (s)',aof_last_cow_size:'上次 AOF 写时复制 (B)',
    aof_rewrites_consecutive_failures:'AOF 连续重写失败次数',aof_pending_bio_fsync:'待同步任务数',aof_delayed_fsync:'延迟同步次数',
    aof_rewrite_scheduled:'已调度 AOF 重写',aof_current_size:'AOF 大小 (B)',aof_base_size:'AOF 基线 (B)'
});

consoleApp.component('engineDiagnostics',{
    bindings:{product:'<'},
    template:`
    <div class="diag-stack">
        <section class="card diag-stack">
            <div><h2 class="card-title">Valkey 内核诊断</h2>
                <p>查询单台主库或副本。事件耗时按毫秒统计，命令直方图按微秒统计。与 Proxy 端请求采样分开。</p></div>
            <form class="diag-controls" ng-submit="$ctrl.load()">
                <label class="form-label">引擎节点<select class="form-control" ng-model="$ctrl.node" ng-disabled="$ctrl.busy" ng-options="n as $ctrl.label(n) for n in $ctrl.view.nodes track by n.address"></select></label>
                <label class="form-label">直方图命令<input class="form-control" ng-model="$ctrl.command" placeholder="get" maxlength="129"></label>
                <label class="form-label">延迟事件<select class="form-control" ng-model="$ctrl.event" ng-options="e for e in $ctrl.events"></select></label>
                <button class="button button-primary" ng-disabled="$ctrl.busy">查询内核</button>
            </form>
            <p role="alert" ng-if="$ctrl.error" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
            <span ng-if="$ctrl.view.selected.address">采集对象 {{$ctrl.view.selected.address}} · {{$ctrl.view.at*1000 | date:'yyyy-MM-dd HH:mm:ss'}}</span>
            <div class="diag-outcomes"><span ng-repeat="(key,value) in $ctrl.view.status">{{key}} · {{$ctrl.status[value]||value}}</span></div>
            <p ng-if="$ctrl.view.doctor">DOCTOR · {{$ctrl.doctor[$ctrl.view.doctor]}} {{$ctrl.view.tips.join(' · ')}}</p>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view.status.node==='ok'">
            <h2 class="card-title">命令耗时 · {{$ctrl.view.command}}</h2>
            <div ng-repeat="h in $ctrl.view.histograms" class="diag-scroll">
                <h3>{{h.name}} · {{h.calls}} 次</h3>
                <table class="diag-table" aria-label="内核命令直方图"><thead><tr><th>桶上界 (μs)</th><th>累计次数</th><th>桶内次数</th><th>累计占比</th></tr></thead>
                <tbody><tr ng-repeat="point in h.buckets_us"><td>{{point[0]}}</td><td>{{point[1]}}</td><td>{{point[1]-(h.buckets_us[$index-1][1]||0)}}</td>
                <td><meter max="{{h.calls}}" value="{{point[1]}}"></meter> {{100*point[1]/h.calls|number:2}}%</td></tr></tbody></table>
            </div>
            <p ng-if="!$ctrl.view.histograms.length">此命令没有可用直方图。请核对命令名、访问量和节点权限。</p>
            <h2 class="card-title">事件峰值</h2>
            <div class="diag-scroll"><table class="diag-table" aria-label="内核事件"><thead><tr><th>事件</th><th>最近时间</th><th>最近 (ms)</th><th>最高 (ms)</th><th>累计 (ms)</th><th>次数</th></tr></thead>
                <tbody><tr ng-repeat="e in $ctrl.view.latest"><td><button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.selectEvent(e.name)">{{e.name}}</button></td>
                <td>{{e.at*1000|date:'yyyy-MM-dd HH:mm:ss'}}</td><td>{{e.latest_ms}}</td><td>{{e.max_ms}}</td><td>{{e.total_ms==null?'—':e.total_ms}}</td><td>{{e.count==null?'—':e.count}}</td></tr></tbody></table></div>
            <p ng-if="$ctrl.view.omitted">已忽略 {{$ctrl.view.omitted}} 个未识别的事件。</p>
            <details><summary>{{$ctrl.view.event}} · 事件历史 ({{$ctrl.view.history.length||0}})</summary>
                <p ng-repeat="p in $ctrl.view.history">{{p[0]*1000 | date:'yyyy-MM-dd HH:mm:ss'}} · {{p[1]}} ms</p>
            </details>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view.metrics">
            <div class="diag-controls"><h2 class="card-title">节点指标</h2><label class="form-label">筛选指标<input type="search" class="form-control" ng-model="$ctrl.query"></label></div>
            <div class="diag-scroll"><table class="diag-table" aria-label="内核指标"><thead><tr><th>指标</th><th>当前值</th><th>历史字段</th></tr></thead>
            <tbody><tr ng-repeat="row in $ctrl.metrics | filter:$ctrl.query"><td>{{row.label}}</td><td>{{row.value}}</td><td><code>{{row.name}}</code></td></tr></tbody></table></div>
        </section>
    </div>`,
    controller:['Api','EngineMetricLabels',function(Api,labels){
        const c=this;
        let epoch=0;
        c.label=n=>'G'+n.group+' · '+n.address+(n.role==='primary'?' 主库':' 副本');
        c.status={ok:'正常',denied:'权限不足',timeout:'超时',unsupported:'不支持',empty:'没有节点',invalid:'响应异常',role_mismatch:'角色不符'};
        c.doctor={disabled:'监控未启用，可在参数管理中核对 latency-monitor-threshold。',spikes:'已观测到延迟尖峰。',quiet:'未观测到尖峰。',advice:'内核建议核对系统配置。'};
        c.load=()=>{
            const id=++epoch,q=new URLSearchParams({command:c.command||'get',event:c.event});
            if(c.node){q.set('group',c.node.group);q.set('index',c.node.index);}
            c.busy=true;c.error='';
            return Api.request('GET',c.product,'/api/topom/diagnostics/valkey/{xauth}?'+q).then(v=>{
                if(id!==epoch)return;
                c.view=v;c.node=v.nodes?.find(n=>n.address===v.selected.address);
                c.events=[...new Set(['command','fast-command','fork',v.event,...(v.latest||[]).map(e=>e.name)])];
                c.metrics=Object.entries(v.metrics||{}).map(([name,value])=>({name,label:labels[name]||name,
                    value:name==='rdb_last_save_time'?new Date(value*1000).toLocaleString():Number(value.toFixed(4))}));
            }).catch(e=>{if(id===epoch){c.error=Api.errorMessage(e);c.view=null;}})
                .finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.selectEvent=e=>{c.event=e;c.node=c.view.selected;c.load();};
        c.$onChanges=()=>{c.command='get';c.event='command';c.events=['command','fast-command','fork'];c.view=c.node=null;c.load();};
        c.$onDestroy=()=>{epoch++;};
    }]
});

'use strict';

consoleApp.constant('MigrationChecks',{
    states:{passed:'预检通过',review:'需复核',running:'校验中',canceled:'已取消',none:'尚未校验',failed:'失败',different:'发现差异',equal:'本次扫描一致'},
    phases:{preflight:'连接预检',source:'扫描源端',target:'扫描目标',compare:'比较索引',finish:'已结束'},
    errors:{preflight:'实例身份、拓扑或 DB 检查失败。',read:'读取失败，请核对权限、连接与主节点。',index:'校验索引错误或超出磁盘预算。',topology:'拓扑或实例发生变化。',
        incomplete:'部分键未能确认，需在写入稳定后再次校验。',worker:'检查进程失败，请核对连接权限及 worker 版本。',timeout:'检查超时。',
        commands:'未确认所需命令，请核对后端版本和 COMMAND INFO 权限。',storage:'保存报告失败。',interrupted:'上次校验中断。',canceled:'已停止校验。'},
    warnings:{tls:'迁移端使用 TLS，但未验证服务器证书。',replica:'迁移偏好副本，数据校验以主节点为准。',flush:'实际执行时会清空所有目标 DB。',skip:'同名键按跳过策略处理。',commands:'命令过滤会影响增量结果。',source_slots:'手工源包含没有 slot 表的分片，无法验证该分片归属。',mixed:'跨引擎迁移有对象编码限制。',empty:'双方范围内均无键，请核对筛选条件。'},
    issues:{duplicate:'重复来源',expired:'检查时过期或消失',extra:'目标多余',missing:'目标缺失',unsupported:'对象过大或无法解码',
        type:'类型',stream:'Stream 表示差异',content:'内容',ttl:'TTL',source_slot:'源分片归属',target_slot:'目标分片归属'}
});

consoleApp.component('migrationPreflight',{
    bindings:{product:'<',build:'&',editor:'<',topology:'<',blocked:'<'},
    template:`
    <section class="panel diag-stack" aria-label="迁移兼容性预检">
        <h3 class="card-title">迁移前检查</h3>
        <p class="form-hint">按表单连接两端并检查实例身份、数据库和命令元数据。不会启动迁移或清空数据。命令存在不代表当前账号有权执行。</p>
        <div class="diag-controls">
            <button class="button button-secondary" type="button" ng-disabled="$ctrl.blocked||$ctrl.busy" ng-click="$ctrl.run()">{{$ctrl.busy?'预检中…':'只读预检'}}</button>
            <button class="text-button" type="button" ng-click="$ctrl.list()" ng-disabled="$ctrl.loading">迁移命令清单</button>
        </div>
        <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
        <div class="diag-stack" ng-if="$ctrl.result" role="status">
            <strong>{{$ctrl.labels.states[$ctrl.result.state]}} · {{$ctrl.labels.errors[$ctrl.result.error]}}</strong>
            <div ng-repeat="k in ['source','target']">
                <p>{{k==='source'?'源端':'目标端'}} · {{$ctrl.result[k].nodes}} 台 · {{$ctrl.result[k].valkey?'Valkey':'Redis'}} · {{$ctrl.result[k].required.join('、')}}</p>
                <p ng-if="$ctrl.result[k].missing.length">缺失命令 {{$ctrl.result[k].missing.join('、')}}</p>
                <p ng-if="$ctrl.result[k].command_unknown">命令元数据不可用</p>
            </div>
            <p class="form-hint" ng-repeat="k in $ctrl.result.warnings">{{$ctrl.labels.warnings[k]}}</p>
        </div>
        <div ng-if="$ctrl.visible">
            <p class="form-hint">清单来自迁移内核的命令解析表。实际迁移还受命令过滤、所在分片、事务和引擎限制。全局清库命令默认受保护。</p>
            <label class="form-label">按命令筛选<input class="form-control" ng-model="$ctrl.keyword" placeholder="例如 RESTORE"></label>
            <div class="diag-scroll" style="max-height:220px">
                <table class="diag-table" aria-label="可识别的命令">
                    <thead><tr><th>命令</th><th>分类</th><th>取键规则</th></tr></thead>
                    <tbody><tr ng-repeat="x in $ctrl.commands | filter:{name:$ctrl.keyword}"><td>{{x.name}}</td><td>{{x.category}}</td><td>{{x.has_keys?'按参数取键':'无键或独立处理'}}</td></tr></tbody>
                </table>
            </div>
        </div>
    </section>`,
    controller:['Api','MigrationChecks','$scope',function(Api,labels,$scope){
        const c=this;c.labels=labels;
        let epoch=0,request=0;
        const invalidate=()=>{epoch++;c.result=null;c.error='';c.busy=false;};
        $scope.$watch(()=>c.editor,invalidate,true);
        c.$onChanges=changes=>{if(changes.product||changes.topology)invalidate();};
        c.run=()=>{
            const body=c.build();
            if(!body)return;
            const id=++epoch;c.busy=true;c.result=null;c.error='';
            return Api.request('POST',c.product,'/api/topom/data-migration/preflight/{xauth}',body).then(v=>{
                if(epoch===id)c.result=v;
            }).catch(e=>{if(epoch===id)c.error=Api.errorMessage(e);}).finally(()=>{if(epoch===id)c.busy=false;});
        };
        c.list=()=>{
            if(c.commands){c.visible=!c.visible;return;}
            const id=++request;c.loading=true;
            return Api.request('GET',c.product,'/api/topom/data-migration/commands/{xauth}').then(v=>{
                if(request===id){c.commands=v;c.visible=true;}
            }).catch(e=>{if(id===request)c.error=Api.errorMessage(e);}).finally(()=>{if(request===id)c.loading=false;});
        };
        c.$onDestroy=()=>{epoch++;request++;};
    }]
});

consoleApp.component('migrationCheck',{
    bindings:{product:'<',jobId:'<'},
    template:`
    <section class="panel diag-stack" aria-label="迁移数据校验">
        <header class="card-header">
            <div><h2 class="card-title">源端与目标端校验</h2><p>独立扫描两端，按 DB 和键名核对内容、类型与过期时间。请在停写、排空后复核。</p></div>
            <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">查看校验结果</button>
        </header>
        <div class="diag-controls">
            <label class="form-label">每秒键数<input type="number" class="form-control" min="1" max="20000" ng-model="$ctrl.rate" ng-disabled="$ctrl.busy||$ctrl.v.state==='running'"></label>
            <label class="form-label">TTL 容差 ms<input type="number" class="form-control" min="0" max="60000" ng-model="$ctrl.ttl" ng-disabled="$ctrl.busy||$ctrl.v.state==='running'"></label>
            <button type="button" class="button button-primary" ng-if="$ctrl.v.state!=='running'" ng-disabled="$ctrl.busy||!$ctrl.valid()" ng-click="$ctrl.start()">开始只读校验</button>
            <button type="button" class="button button-danger" ng-if="$ctrl.v.state==='running'" ng-disabled="$ctrl.busy" ng-click="$ctrl.load({action:'cancel'})">停止校验</button>
        </div>
        <p class="form-hint">遵循 DB 和键前缀过滤。不会修改数据或切换流量。并发写入和过期可能影响结果，报告会保留最多 100 条差异样例。</p>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <div class="diag-stack" ng-if="$ctrl.v">
            <div class="diag-controls">
                <strong role="status">{{$ctrl.labels.states[$ctrl.v.state]}} · {{$ctrl.labels.phases[$ctrl.v.phase]}} {{$ctrl.date($ctrl.v.updated)}}</strong>
                <button type="button" class="text-button" ng-click="$ctrl.save()" ng-if="!['running','none'].includes($ctrl.v.state)">导出差异报告 JSON</button>
            </div>
            <p ng-if="$ctrl.v.error" class="inline-alert inline-alert--warning">{{$ctrl.labels.errors[$ctrl.v.error]||$ctrl.v.error}}</p>
            <p ng-repeat="x in $ctrl.v.warnings" class="form-hint">{{$ctrl.labels.warnings[x]}}</p>
            <div class="diag-scroll" ng-if="$ctrl.v.started">
                <table class="diag-table" aria-label="两端键数">
                    <thead><tr><th>端点</th><th>节点数</th><th>扫描</th><th>匹配范围</th><th>归属异常</th><th>消失</th><th>TTL 估算</th><th>未解码</th></tr></thead>
                    <tbody><tr ng-repeat="k in ['source','target']">
                        <td>{{k==='source'?'源':'目标'}}</td><td>{{$ctrl.v[k].nodes}}</td><td>{{$ctrl.v[k].scanned}}</td><td>{{$ctrl.v[k].keys}}</td>
                        <td>{{$ctrl.v[k].misplaced}}</td><td>{{$ctrl.v[k].volatile}}</td><td>{{$ctrl.v[k].estimated_ttl}}</td><td>{{$ctrl.v[k].unknown}}</td>
                    </tr></tbody>
                </table>
            </div>
            <div class="diag-outcomes" ng-if="$ctrl.v.phase==='finish'">
                <span ng-repeat="(k,label) in $ctrl.totals">{{label}} <b>{{$ctrl.v[k] | number}}</b></span>
            </div>
            <div class="diag-scroll" ng-if="$ctrl.v.examples.length">
                <table class="diag-table" aria-label="差异键报告">
                    <thead><tr><th>DB</th><th>Key</th><th>源</th><th>目标</th><th>差异</th></tr></thead>
                    <tbody><tr ng-repeat="x in $ctrl.v.examples">
                        <td>{{x.db}}</td><td>{{x.base64?'Base64 · ':''}}{{x.truncated?'截断 · ':''}}{{x.key}}</td>
                        <td>{{x.source_type||'—'}}</td><td>{{x.target_type||'—'}}</td>
                        <td><span ng-repeat="reason in x.issues">{{$ctrl.labels.issues[reason]||reason}} </span></td>
                    </tr></tbody>
                </table>
            </div>
        </div>
    </section>`,
    controller:['Api','Confirm','MigrationChecks','$interval','$window',function(Api,Confirm,labels,$interval,win){
        const c=this;c.labels=labels;
        c.totals={equal:'相同',different:'差异键',missing:'目标缺失',extra:'目标多余',types:'类型',content:'内容',ttl:'TTL',uncertain:'待核对'};
        let epoch=0;
        c.date=x=>x?new Date(x*1000).toLocaleString():'';
        c.valid=()=>Number.isInteger(c.rate)&&c.rate>0&&c.rate<=20000&&Number.isInteger(c.ttl)&&c.ttl>=0&&c.ttl<=60000;
        c.load=body=>{
            const seq=++epoch;c.busy=true;c.error='';
            return Api.request(body?'PUT':'GET',c.product,'/api/topom/data-migration/check/{xauth}/'+Api.segment(c.jobId),body).then(v=>{
                if(seq===epoch)c.v=v;
            }).catch(e=>{if(seq===epoch){c.error=Api.errorMessage(e);c.v=null;}}).finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.start=()=>{
            const seq=epoch;c.busy=true;
            return Confirm.open({title:'开始扫描两端数据？',message:'每秒最多核对 '+c.rate+' 个键，TTL 容差 '+c.ttl+' ms。校验会产生额外读负载并替换上次报告。',details:[c.jobId],confirmText:'确认校验'})
                .then(()=>{if(seq===epoch)return c.load({action:'start',keys_per_second:c.rate,ttl_tolerance_ms:c.ttl});},()=>{if(seq===epoch)c.busy=false;});
        };
        c.save=()=>{
            const url=win.URL.createObjectURL(new Blob([angular.toJson({job:c.jobId,result:c.v},true)],{type:'application/json'}));
            const a=win.document.createElement('a');a.href=url;a.download='migration-check-'+c.jobId+'.json';a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(url),1000);
        };
        c.$onChanges=()=>{epoch++;c.rate=500;c.ttl=1000;c.busy=false;c.v=null;c.error='';};
        const timer=$interval(()=>{if(c.v?.state==='running'&&!c.busy)c.load();},2000);
        c.$onDestroy=()=>{epoch++;$interval.cancel(timer);};
    }]
});

consoleApp.component('migrationReport',{
    bindings:{product:'<',jobId:'<'},
    template:`
    <section class="panel diag-stack" aria-label="迁移完成报告">
        <header class="card-header">
            <div><h2 class="card-title">完成报告与切换检查</h2><p>报告按查看时点生成，切换流量前请刷新并逐项复核。</p></div>
            <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">{{$ctrl.v?'刷新报告':'查看完成报告'}}</button>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <div ng-if="$ctrl.v" class="diag-stack">
            <div class="diag-controls">
                <b>{{$ctrl.v.state}} · {{$ctrl.v.as_of | date:'yyyy-MM-dd HH:mm:ss'}}</b>
                <span>耗时 {{$ctrl.v.elapsed_seconds|number:1}} 秒 · 读 {{$ctrl.v.stats.read_count|number}} · 写 {{$ctrl.v.stats.write_count|number}}</span>
                <button type="button" class="text-button" ng-click="$ctrl.save()">导出完成报告 JSON</button>
            </div>
            <change-record kind="migration" product="$ctrl.product" source="$ctrl.v" identity="$ctrl.jobId"></change-record>
            <p>{{$ctrl.recovery[$ctrl.v.recovery]}} 每分片重连上限 {{$ctrl.v.reconnect_limit_per_shard}} 次，累计成功 {{$ctrl.v.stats.reconnects||0}} 次。</p>
            <div class="diag-scroll" ng-if="$ctrl.v.checkpoints.length">
                <table class="diag-table" aria-label="逐分片停写确认">
                    <thead><tr><th>分片</th><th>接收</th><th>解析</th><th>目标确认</th><th>停写位置</th><th>进度核对</th></tr></thead>
                    <tbody><tr ng-repeat="x in $ctrl.v.checkpoints">
                        <td>{{x.shard}}</td><td>{{x.received}}</td><td>{{x.parsed}}</td><td>{{x.applied}}</td>
                        <td>{{x.cutover||'—'}}</td><td>{{x.confirmed?'已覆盖':'待确认'}}</td>
                    </tr></tbody>
                </table>
            </div>
            <p>最近校验 · {{$ctrl.states[$ctrl.v.check_state]}} · 相同 {{$ctrl.v.equal|number}} · 差异 {{$ctrl.v.different|number}} · 待核对 {{$ctrl.v.uncertain||0|number}}</p>
            <div ng-repeat="(k,ok) in $ctrl.v.checks">
                <b>{{ok?'通过':'待核对'}}</b> · {{$ctrl.labels[k]}}
            </div>
            <strong>切换前人工检查</strong>
            <ol><li ng-repeat="k in $ctrl.v.manual">{{$ctrl.labels[k]}}</li></ol>
            <p class="form-hint">不会自动切流。校验后若发生写入、过期或拓扑变化，请重新核对。</p>
        </div>
    </section>`,
    controller:['Api','MigrationChecks','$window',function(Api,labels,win){
        const c=this;
        c.states=labels.states;
        c.labels={finished:'正确结束且退出码为零',drained:'所有分片已追平，无积压与启动残留',
            topology:'任务配置匹配，当前产品自动拓扑未变化',offsets:'目标逐分片覆盖停写位置',
            verification:'任务结束后完成非空全量校验且范围内无差异',
            freeze:'确认业务停写，关闭双写与定时写入，保持源端只读。',
            backup:'核对可恢复备份、目标容量与持久化情况。',
            scope:'复核端点、主节点、slot 表、过滤条件、跳过策略与 TTL 容差。',
            sample:'抽查关键业务数据和权限，确认连接参数、延迟与告警。',
            rollback:'准备流量回退和新增写入对账方案，再分批切换并观察。'};
        c.recovery={disabled:'未启用源端重连。',live_only:'仅当前进程可从已确认位置续读。',
            finished:'进程已结束，无法从旧目录继续。',review:'禁止盲目重放。请核对目标数据，必要时以隔离空目标重新迁移。'};
        let epoch=0;
        c.$onChanges=()=>{epoch++;c.busy=false;c.v=null;c.error='';};
        c.$onDestroy=()=>{epoch++;};
        c.load=()=>{
            const seq=++epoch;c.busy=true;c.v=null;c.error='';
            return Api.request('GET',c.product,'/api/topom/data-migration/report/{xauth}/'+Api.segment(c.jobId))
                .then(v=>{if(seq===epoch)c.v=v;})
                .catch(e=>{if(seq===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.save=()=>{
            const url=win.URL.createObjectURL(new Blob([angular.toJson(c.v,true)],{type:'application/json'}));
            const a=win.document.createElement('a');a.href=url;a.download='migration-report-'+c.jobId+'.json';a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(url),1000);
        };
    }]
});

'use strict';

dashboard.component('backupSets',{
    bindings:{product:'<'},
    template:`
    <section class="panel diag-stack" aria-label="备份归档">
        <header class="card-header">
            <div><h2 class="card-title">备份归档</h2><p>逐组复制现有 RDB，保留采集时的分组和槽归属。不会触发后端生成新快照。</p></div>
            <div class="card-actions">
                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">刷新备份</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy||!$ctrl.v.available||$ctrl.v.active" ng-click="$ctrl.change('collect')">立即归档</button>
            </div>
        </header>
        <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
        <p ng-if="$ctrl.v.issue" role="status" class="inline-alert inline-alert--warning">{{$ctrl.reason($ctrl.v.issue)}}</p>
        <div class="diag-stack" ng-if="$ctrl.v.enabled&&$ctrl.v.source">
            <div class="diag-outcomes">
                <span>来源 <b>{{$ctrl.v.source==='directory'?'指定目录':'主节点 HTTP 导出'}}</b></span>
                <span>存储 <b>{{$ctrl.v.s3?'本地 + S3':'本地'}}</b></span>
                <span>本地保留 <b>{{$ctrl.v.retention_days}} 天</b></span>
                <span>已归档 <b>{{$ctrl.size($ctrl.v.used)}} / {{$ctrl.size($ctrl.v.budget)}}</b></span>
                <span>调度 <b>{{$ctrl.v.interval_seconds?'每 '+($ctrl.v.interval_seconds/60|number:1)+' 分钟':'手工'}}</b></span>
                <span ng-if="$ctrl.v.next_at">下次 <b>{{$ctrl.v.next_at===1?'首次调度':$ctrl.date($ctrl.v.next_at)}}</b></span>
            </div>
            <div class="inline-alert inline-alert--warning" ng-if="$ctrl.v.missing.length||$ctrl.v.stale.length||$ctrl.v.unknown.length" role="status">
                <div>
                    <p ng-if="$ctrl.v.missing.length">缺少备份的 Group · {{$ctrl.v.missing.join('、')}}</p>
                    <p ng-if="$ctrl.v.stale.length">快照过期的 Group · {{$ctrl.v.stale.join('、')}}</p>
                    <p ng-if="$ctrl.v.unknown.length">无法确认生成时间的 Group · {{$ctrl.v.unknown.join('、')}}</p>
                </div>
            </div>
            <p class="form-hint">按文件生成时间判断新鲜度，阈值 {{$ctrl.v.stale_after / 3600 | number:1}} 小时。各组快照独立生成，无法保证全局一致性。S3 对象保留期由桶策略管理。</p>
            <empty-state ng-if="!$ctrl.v.sets.length" title="还没有备份集" description="配置源目录或已开启的导出入口后可立即归档。" icon="database"></empty-state>
            <div class="diag-scroll" ng-if="$ctrl.v.sets.length">
                <table class="diag-table" aria-label="备份集目录">
                    <thead><tr><th>采集开始</th><th>触发</th><th>状态</th><th>已归档组</th><th>文件大小</th><th>快照时间差</th><th>S3 已核验</th><th>操作</th></tr></thead>
                    <tbody><tr ng-repeat="s in $ctrl.pageRows track by s.id">
                        <td>{{$ctrl.date(s.created_at)}}</td><td>{{s.scheduled?'定时':'手工'}}</td>
                        <td>{{$ctrl.states[s.state]||s.state}}</td><td>{{s.collected}} / {{s.groups}}</td>
                        <td>{{$ctrl.size(s.bytes)}}</td><td>{{s.skew_seconds==null?'未知':s.skew_seconds+' 秒'}}</td>
                        <td>{{s.s3?(s.manifest?'含清单':s.uploaded+' / '+s.groups+' 组'):'—'}}</td>
                        <td><button class="text-button" ng-disabled="$ctrl.busy" ng-click="$ctrl.load(s.id)">查看详情</button></td>
                    </tr></tbody>
                </table>
            </div>
            <div ng-if="$ctrl.v.sets.length>20" class="diag-controls">
                <button class="text-button" ng-click="$ctrl.paginate(-1)" ng-disabled="!$ctrl.page">上一页</button>
                <span>第 {{$ctrl.page+1}} 页 · 共 {{$ctrl.v.sets.length}} 项</span>
                <button class="text-button" ng-click="$ctrl.paginate(1)" ng-disabled="($ctrl.page+1)*20>=$ctrl.v.sets.length">下一页</button>
            </div>
        </div>
    </section>
    <section class="panel diag-stack" ng-if="$ctrl.s" aria-label="备份集详情">
        <header class="card-header">
            <div><h2 class="card-title">{{$ctrl.states[$ctrl.s.state]}} · {{$ctrl.ops[$ctrl.s.operation]}}</h2>
                <p>{{$ctrl.s.id}} · 更新于 {{$ctrl.date($ctrl.s.updated_at)}}</p></div>
            <div class="card-actions">
                <button class="button button-secondary" ng-disabled="$ctrl.busy||$ctrl.v.active" ng-click="$ctrl.change('verify')">重新校验</button>
                <button class="button button-primary" ng-if="$ctrl.v.s3&&$ctrl.s.bytes" ng-disabled="$ctrl.busy||$ctrl.v.active" ng-click="$ctrl.change('upload')">上传至 S3</button>
                <button class="button button-danger" ng-if="$ctrl.v.active===$ctrl.s.id" ng-disabled="$ctrl.busy" ng-click="$ctrl.change('cancel')">取消操作</button>
            </div>
        </header>
        <p ng-if="$ctrl.s.error" class="inline-alert inline-alert--error" role="alert">{{$ctrl.reason($ctrl.s.error)}}</p>
        <p ng-if="$ctrl.s.location" class="mono" style="overflow-wrap:anywhere">{{$ctrl.s.location}} · {{$ctrl.s.manifest?'远端清单已核验':'远端清单未确认'}}</p>
        <h3 class="card-title">恢复前检查</h3>
        <p class="form-hint">依据归档时的文件和当前拓扑进行离线检查。请在隔离环境演练恢复，控制台不会加载数据或切换业务。</p>
        <div ng-if="$ctrl.s.issues.length" class="inline-alert inline-alert--warning" role="status">
            <div><p ng-repeat="x in $ctrl.s.issues">{{$ctrl.reason(x)}}</p></div>
        </div>
        <p ng-if="!$ctrl.s.issues.length" class="form-hint">未发现文件格式、时间或槽归属异常。</p>
        <p ng-if="!$ctrl.v.download" class="form-hint">当前管理入口未开放原始文件下载。</p>
        <div class="diag-scroll">
            <table class="diag-table" aria-label="备份文件">
                <thead><tr><th>Group</th><th>生成时间</th><th>采集时间</th><th>大小</th><th>格式与 CRC</th><th>键数 / 异组键</th><th>S3</th><th>文件</th></tr></thead>
                <tbody><tr ng-repeat="f in $ctrl.s.files">
                    <td>{{f.group}}</td><td>{{$ctrl.date(f.snapshot_at)}}</td><td>{{$ctrl.date(f.collected_at)}}</td>
                    <td>{{$ctrl.size(f.size)}}</td>
                    <td>{{f.error?$ctrl.reason(f.error):f.format?f.format+(f.crc?' · 已校验':' · 无 CRC'):'等待中'}}</td>
                    <td>{{f.keys}} / {{f.off_slot}}</td>
                    <td>{{f.upload_error?$ctrl.reason(f.upload_error):f.uploaded?'读回一致':'—'}}</td>
                    <td>
                        <a class="text-button" ng-if="f.sha256&&!f.error&&$ctrl.v.download" ng-href="{{$ctrl.link(f)}}" download rel="noreferrer">下载 RDB</a>
                        <details ng-if="f.sha256"><summary>SHA-256</summary><code>{{f.sha256}}</code></details>
                    </td>
                </tr></tbody>
            </table>
        </div>
        <details>
            <summary>采集时拓扑与清单</summary>
            <button class="text-button" ng-click="$ctrl.save()">导出详情 JSON</button>
            <div class="diag-scroll"><table class="diag-table" aria-label="备份拓扑">
                <thead><tr><th>Group</th><th>主节点</th><th>副本</th><th>槽数</th></tr></thead>
                <tbody><tr ng-repeat="g in $ctrl.s.topology.groups"><td>{{g.id}}</td><td>{{g.primary||'—'}}</td><td>{{g.replicas.join('、')||'—'}}</td><td>{{$ctrl.slots[g.id]||0}}</td></tr></tbody>
            </table></div>
        </details>
    </section>`,
    controller:['Api','Format','Confirm','$interval','$window',function(Api,Format,Confirm,$interval,win){
        const c=this,path='/api/topom/rdb-analysis/backups/{xauth}';
        let epoch=0;
        c.size=Format.bytes;
        c.ops={collect:'归档',upload:'上传',verify:'核验',cancel:'取消'};
        c.states={done:'已完成',failed:'失败',partial:'部分完成',review:'待核对',canceled:'已取消',running:'执行中'};
        const reasons={disabled:'备份未启用。请在 Dashboard 配置 backup_enabled 和文件来源。',
            storage:'归档目录或清单不可用，请检查本机磁盘和权限。',source:'来源不可用，检查文件目录或既有 RDB 导出配置。',
            catalog_full:'备份集目录已满，需核对保留期和未上传的文件。',topology:'拓扑缺失、正在变更或与采集时不同。',missing:'有 Group 缺少有效文件。',
            incomplete:'读取未完成',size_limit:'文件或归档总量达到上限',invalid_rdb:'RDB 格式或校验失败',corrupt:'文件缺失或校验失败',
            interrupted:'上次操作中断，请核对实际文件并重新校验。',canceled:'操作已取消，已生成的文件保留。',
            unassigned:'有槽未分配或缺少主节点。',format:'存在与当前引擎格式不符的快照。',no_crc:'有文件未提供有效 CRC 校验值。',
            time_unknown:'部分文件生成时间不明或异常。',skew:'各组快照生成时间不同，需核对业务一致性。',ownership:'存在槽归属与采集拓扑不一致的键。',
            stale:'快照已超过配置的新鲜度阈值。',s3_incomplete:'尚未确认远端备份集完整。',check_failed:'备份尚未通过全部检查。',
            'invalid or unreadable S3 configuration':'请检查 Dashboard 主机上的 S3 配置文件及权限。',
            'S3 upload failed':'S3 上传失败，请核对权限和对象状态。','S3 readback verification failed':'S3 读回校验失败。','S3 destination changed':'存储目标已变更，请核对原始归档目的地。'};
        c.reason=x=>reasons[x]||x;
        c.date=x=>x?new Date(x*1000).toLocaleString():'—';
        c.paginate=delta=>{
            const all=c.v.sets||[];
            c.page=Math.max(0,Math.min(c.page+delta,Math.ceil(all.length/20)-1));
            c.pageRows=all.slice(c.page*20,c.page*20+20);
        };
        c.load=wanted=>{
            const seq=++epoch;c.busy=true;c.error='';
            return Api.request('GET',c.product,path).then(v=>{
                if(seq!==epoch)return;
                c.v=v;c.paginate(0);
                const all=v.sets||[],id=wanted||c.s?.id||v.active;
                const item=all.find(s=>s.id===id)||all[0];
                if(!item){c.s=null;return;}
                return Api.request('GET',c.product,path+'/'+Api.segment(item.id)).then(s=>{
                    if(seq!==epoch)return;
                    c.s=s;
                    c.slots={};
                    for(const n of s.topology.slots||[])c.slots[n]=(c.slots[n]||0)+1;
                });
            }).catch(e=>{if(seq===epoch){c.s=null;c.error=Api.errorMessage(e);}}).finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.change=action=>{
            const seq=epoch;
            const q=action==='collect'?{action}:{action,id:c.s.id,revision:c.s.revision};
            const prompts={collect:'将按当前拓扑逐组复制已有文件。'+(c.v.s3?'同时上传至对象存储并读回校验。':'文件仅保留在本地归档目录。'),
                upload:'将向已配置的对象存储发送备份文件并读回校验，不覆盖内容不同的同名对象。',
                verify:'重新计算文件摘要，已配置 S3 的备份还会从远端读取文件。',cancel:'停止后续操作。已归档文件和已完成的远端对象会保留。'};
            c.busy=true;c.error='';
            return Confirm.open({title:c.ops[action]+'备份操作？',message:prompts[action],details:q.id?[q.id]:[c.product],confirmText:'确认'+c.ops[action],danger:action==='cancel'})
                .then(()=>{
                    if(seq!==epoch)return;
                    return Api.request('PUT',c.product,path,q).then(v=>{if(seq===epoch){c.page=0;return c.load(v.id);}});
                },angular.noop)
                .catch(e=>{if(seq===epoch)c.error=Api.errorMessage(e);})
                .finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.link=f=>Api.isMock()?'':path.replace('{xauth}',genXAuth(c.product))+'/'+Api.segment(c.s.id)+'/'+f.group+'?forward='+Api.segment(c.product);
        c.save=()=>{
            const url=win.URL.createObjectURL(new Blob([angular.toJson(c.s,true)],{type:'application/json'}));
            const a=win.document.createElement('a');a.href=url;a.download='backup-'+c.s.id+'.json';a.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(url),1000);
        };
        c.$onChanges=()=>{c.page=0;c.s=c.v=null;c.load();};
        const timer=$interval(()=>{if(!c.busy&&(c.v?.active||c.s?.state==='running'))c.load();},3000);
        c.$onDestroy=()=>{epoch++;$interval.cancel(timer);};
    }]
});

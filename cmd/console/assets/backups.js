'use strict';

consoleApp.component('backupSets',{
    bindings:{product:'<'},
    template:`
    <section class="panel diag-stack" aria-label="备份归档">
        <header class="card-header">
            <div><h2 class="card-title">备份归档</h2><p>常规归档只复制已有 RDB。主动持久化需要单独启用并确认。</p></div>
            <div class="card-actions">
                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">刷新备份</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy||!$ctrl.v.available||$ctrl.v.active" ng-click="$ctrl.change('collect')">立即归档</button>
            </div>
        </header>
        <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
        <p ng-if="$ctrl.v.issue" role="status" class="inline-alert inline-alert--warning">{{$ctrl.reason($ctrl.v.issue)}}</p>
        <div class="diag-stack" ng-if="$ctrl.v.enabled&&$ctrl.v.source">
            <section class="diag-stack recovery-readiness" ng-if="$ctrl.v.readiness" aria-label="灾备就绪度">
                <header class="card-header">
                    <div><h3 class="card-title">灾备就绪度</h3>
                        <p class="form-hint">采样于 {{$ctrl.date($ctrl.d.sampled_unix)}} · 归档目录中的记录，仍需在隔离目标上演练。</p></div>
                    <button class="text-button" ng-if="$ctrl.point" ng-disabled="$ctrl.busy" ng-click="$ctrl.load($ctrl.point.id)">查看候选集</button>
                </header>
                <div class="recovery-facts">
                    <span ng-class="{'evidence-warning':$ctrl.d.fresh!==$ctrl.d.groups||!$ctrl.d.groups}">文件在时限内 <b>{{$ctrl.d.fresh}} / {{$ctrl.d.groups}} 组</b></span>
                    <span ng-class="{'evidence-warning':!$ctrl.d.topology_stable}">当前拓扑 <b>{{$ctrl.d.topology_stable?'稳定且 slot 已分配':'待复查'}}</b></span>
                    <span ng-class="{'evidence-warning':!$ctrl.point||$ctrl.point.age_seconds>$ctrl.v.stale_after}">候选集最旧快照 <b>{{$ctrl.point?($ctrl.age($ctrl.point.age_seconds)+'前'):'无候选集'}}</b></span>
                    <span ng-if="$ctrl.point">组间时间差 <b>{{$ctrl.point.skew_seconds}} 秒</b></span>
                    <span ng-if="$ctrl.point">共同停写 <b>{{$ctrl.point.coordinated?'已记录各组同时停写':'尚未确认各组同时停写'}}</b></span>
                    <span ng-if="$ctrl.point">S3 清单 <b>{{$ctrl.point.remote_manifest?'已确认':'该备份集尚未确认 S3 清单'}}</b></span>
                    <span ng-if="$ctrl.point">备份集读取校验 <b>{{$ctrl.point.readback_at?$ctrl.date($ctrl.point.readback_at):'尚未确认独立读取校验结果'}}</b></span>
                </div>
                <p class="inline-alert inline-alert--warning" ng-if="!$ctrl.point">没有与当前拓扑匹配的完整候选集。检查 slot、归档任务、文件时间与远端清单，不能拼接各组最新文件。</p>
                <p class="inline-alert inline-alert--warning" ng-if="$ctrl.point.age_seconds>$ctrl.v.stale_after">最旧快照已超过时效阈值，请在恢复前评估可能丢失的更新。</p>
                <p class="form-hint">原地闪回 · {{$ctrl.scopePITR[$ctrl.d.pitr]||'条件待核实'}}。etcd 元数据备份、目标网络隔离和应用对账需另行确认。</p>
                <details ng-if="$ctrl.v.restore_enabled">
                    <summary>本目标的恢复记录 · {{$ctrl.d.drills.length || 0}} 次 · 最近成功 {{$ctrl.lastDrill?$ctrl.date($ctrl.lastDrill.finished_at):'未记录'}}</summary>
                    <p class="form-hint">只显示当前源集群最近 20 次实际执行。耗时从提交到任务结束，未包含业务切换。预检不计入。</p>
                    <div class="diag-scroll" ng-if="$ctrl.d.drills.length"><table class="diag-table" aria-label="恢复执行记录">
                        <thead><tr><th>结束时间</th><th>源备份集</th><th>结果</th><th>组进度</th><th>回读键</th><th>跳过过期</th><th>耗时</th></tr></thead>
                        <tbody><tr ng-repeat="item in $ctrl.d.drills track by item.id"><td>{{$ctrl.date(item.finished_at)}}</td>
                            <td class="mono">{{item.set_id}}</td><td>{{$ctrl.states[item.state]||'未知'}}</td><td>{{item.completed}} / {{item.groups}}</td>
                            <td>{{item.verified}}</td><td>{{item.expired}}</td><td>{{item.duration_seconds}} 秒</td>
                        </tr></tbody>
                    </table></div>
                </details>
            </section>
            <div class="diag-stack" ng-if="$ctrl.v.snapshot_enabled||$ctrl.v.rewrite_enabled">
                <div class="diag-controls">
                    <button class="button button-primary" ng-if="$ctrl.v.snapshot_enabled" ng-disabled="$ctrl.busy||$ctrl.v.active||!$ctrl.v.available||!$ctrl.v.in_window" ng-click="$ctrl.persist('snapshot')">生成并归档全部组</button>
                    <button class="button button-danger" ng-if="$ctrl.v.coordinated_enabled" ng-disabled="$ctrl.busy||$ctrl.v.active||!$ctrl.v.available||!$ctrl.v.in_window||$ctrl.v.targets.length>$ctrl.v.coordinated_max_groups" ng-click="$ctrl.persist('coordinated')">停写并协调快照</button>
                    <label class="form-label">单组维护<select class="form-control" ng-model="$ctrl.group" ng-options="g.id as ('G'+g.id+' · '+g.primary) for g in $ctrl.v.targets"><option value="">请选择主库</option></select></label>
                    <button class="button button-secondary" ng-if="$ctrl.v.snapshot_enabled" ng-disabled="$ctrl.busy||$ctrl.v.active||!$ctrl.v.in_window||!$ctrl.group" ng-click="$ctrl.persist('bgsave')">仅生成 RDB</button>
                    <button class="button button-secondary" ng-if="$ctrl.v.rewrite_enabled" ng-disabled="$ctrl.busy||$ctrl.v.active||!$ctrl.v.in_window||!$ctrl.group" ng-click="$ctrl.persist('rewrite')">重写 AOF</button>
                </div>
                <p class="form-hint" ng-if="$ctrl.v.coordinated_enabled">协调快照会对所有主库并发执行 BGSAVE，每台暂停写入 {{$ctrl.v.pause_ms}} 毫秒。当前 {{$ctrl.v.targets.length}} 组，上限 {{$ctrl.v.coordinated_max_groups}} 组。请先停写并排空在途请求。</p>
                <p class="form-hint">维护窗口 {{$ctrl.v.window||'全天'}} (UTC+8) · 并发 {{$ctrl.v.parallel}} · {{$ctrl.v.in_window?'当前可发起':'窗口外暂停发起'}} · 定时任务{{$ctrl.v.scheduled_snapshot?'先生成快照':'仅归档已有文件'}}。单组维护不会创建归档。</p>
            </div>
            <section class="diag-stack" ng-if="$ctrl.v.restore_enabled" aria-label="隔离恢复">
                <h3>恢复到隔离空集群</h3>
                <p ng-if="$ctrl.v.require_coordinated">当前目标只接受已核实停写窗口的协调备份集。</p>
                <p>来源 {{$ctrl.v.restore_product}} → 目标 {{$ctrl.v.target_product}}。先断开业务和外部写入，保留空白主库，移除 Proxy、副本和 Sentinel。恢复会加载归档中的函数库。</p>
                <div class="diag-controls">
                    <label class="form-label">源备份集 ID<input class="form-control" ng-model="$ctrl.restoreID" maxlength="36" autocomplete="off"></label>
                    <button class="button button-secondary" ng-click="$ctrl.recover('preflight')" ng-disabled="$ctrl.busy||$ctrl.v.active||!$ctrl.restoreID">只读预检</button>
                    <button class="button button-danger" ng-if="$ctrl.v.restore.state==='running'" ng-disabled="$ctrl.busy" ng-click="$ctrl.recover('stop_restore')">停止恢复任务</button>
                </div>
                <div ng-if="$ctrl.v.restore" class="diag-stack">
                    <p>{{$ctrl.v.restore.operation==='preflight'?'预检':'恢复'}} · {{$ctrl.states[$ctrl.v.restore.state]}} · 备份集 {{$ctrl.v.restore.set_id}}</p>
                    <p>检查 {{$ctrl.v.restore.checked}} / {{$ctrl.v.restore.groups}} 组 · 已保存 {{$ctrl.v.restore.completed}} 组 · 归档 {{$ctrl.v.restore.keys}} 键 · 写入 {{$ctrl.v.restore.restored}} · 跳过过期 {{$ctrl.v.restore.expired}} · 回读 {{$ctrl.v.restore.verified}} · 每组函数库 {{$ctrl.v.restore.libraries}}</p>
                    <p>最早快照 {{$ctrl.date($ctrl.v.restore.oldest_snapshot)}} · 组间跨度 {{$ctrl.v.restore.skew_seconds}} 秒。{{$ctrl.v.restore.coordinated?'已核实协调快照窗口。':'未确认共同停写窗口。'}}请核对跨组业务样本。</p>
                    <p role="alert" class="inline-alert inline-alert--warning" ng-if="$ctrl.v.restore.error">{{$ctrl.restoreIssue($ctrl.v.restore.error)}}。请先核对目标，未完成的写入不会自动撤销。</p>
                    <div class="diag-controls" ng-if="$ctrl.v.restore.operation==='preflight'&&$ctrl.v.restore.state==='done'">
                        <label class="form-label">输入目标集群名确认<input class="form-control" ng-model="$ctrl.target" autocomplete="off"></label>
                        <button class="button button-danger" ng-click="$ctrl.recover('restore')" ng-disabled="$ctrl.busy||$ctrl.v.active||!$ctrl.v.in_window||$ctrl.target!==$ctrl.v.target_product||$ctrl.restoreID!==$ctrl.v.restore.set_id||$ctrl.v.restore.topology_digest!==$ctrl.v.topology_digest">执行隔离恢复</button>
                        <span>预检有效期 10 分钟，仅在维护窗口内执行。</span>
                    </div>
                </div>
            </section>
            <div class="diag-outcomes">
                <span>来源 <b>{{$ctrl.v.source==='directory'?'指定目录':'主库 HTTP 导出'}}</b></span>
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
            <p class="form-hint">按文件生成时间判断是否过期，有效期为 {{$ctrl.v.stale_after / 3600 | number:1}} 小时。普通快照独立生成，时间相同也不能证明曾共同停写。S3 对象保留期由桶策略管理。</p>
            <empty-state ng-if="!$ctrl.v.sets.length" title="还没有备份集" description="配置源目录或已开启的导出入口后可立即归档。" icon="database"></empty-state>
            <div class="diag-scroll" ng-if="$ctrl.v.sets.length">
                <table class="diag-table" aria-label="备份集目录">
                    <thead><tr><th>采集开始</th><th>触发</th><th>状态</th><th>已归档组</th><th>文件大小</th><th>快照时间差</th><th>S3 已核验</th><th>操作</th></tr></thead>
                    <tbody><tr ng-repeat="s in $ctrl.pageRows track by s.id">
                        <td>{{$ctrl.date(s.created_at)}}</td><td>{{s.scheduled?'定时':'手工'}} · {{$ctrl.ops[s.operation]}}<small ng-if="s.coordinated && s.operation!=='coordinated'"> · 协调备份集</small></td>
                        <td>{{$ctrl.states[s.state]||s.state}}</td><td>{{s.only_group?("维护 G"+s.only_group):(s.collected+" / "+s.groups)}}</td>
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
                <button class="button button-secondary" ng-if="!$ctrl.s.only_group" ng-disabled="$ctrl.busy||$ctrl.v.active" ng-click="$ctrl.change('verify')">重新校验</button>
                <button class="button button-primary" ng-if="$ctrl.v.s3&&$ctrl.s.bytes" ng-disabled="$ctrl.busy||$ctrl.v.active" ng-click="$ctrl.change('upload')">上传至 S3</button>
                <button class="button button-danger" ng-if="$ctrl.v.active===$ctrl.s.id" ng-disabled="$ctrl.busy" ng-click="$ctrl.change('cancel')">取消操作</button>
            </div>
        </header>
        <p ng-if="$ctrl.s.error" class="inline-alert inline-alert--error" role="alert">{{$ctrl.reason($ctrl.s.error)}}</p>
        <p ng-if="$ctrl.s.location" class="mono" style="overflow-wrap:anywhere">{{$ctrl.s.location}} · {{$ctrl.s.manifest?'远端清单已核验':'远端清单未确认'}}</p>
        <div class="diag-scroll" ng-if="$ctrl.s.fresh||$ctrl.s.only_group">
            <h3>各分组的持久化结果</h3>
            <p ng-if="$ctrl.s.snapshot_window">共同暂停窗口已核对 · 暂停 {{$ctrl.s.snapshot_window.pause_ms}} 毫秒 · 发起暂停至全部确认 fork 耗时 {{$ctrl.s.snapshot_window.elapsed_ms}} 毫秒。另需检查每个文件和整批任务的最终状态。</p>
            <table class="diag-table" aria-label="各分组的持久化结果"><thead><tr><th>Group</th><th>结果</th><th>内核已接受</th><th>计数前后</th><th>上次 LASTSAVE</th><th>本次 LASTSAVE</th><th ng-if="$ctrl.s.coordinated">确认时剩余暂停</th></tr></thead>
                <tbody><tr ng-repeat="f in $ctrl.s.files" ng-if="!$ctrl.s.only_group||f.group===$ctrl.s.only_group">
                    <td>{{f.group}}</td><td>{{$ctrl.reason(f.persistence.status||'not_started')}}</td><td>{{f.persistence.accepted?'是':'未确认'}}</td>
                    <td>{{f.persistence.before}} → {{f.persistence.after}}</td>
                    <td>{{$ctrl.date(f.persistence.previous_save)}}</td><td>{{$ctrl.date(f.persistence.last_save)}}</td><td ng-if="$ctrl.s.coordinated">{{f.persistence.pause_remaining_ms ? f.persistence.pause_remaining_ms+' ms' : '未确认'}}</td>
                </tr></tbody>
            </table>
            <p class="form-hint">取消只停止等待和后续派发。内核已接受或结果未知时，先在内核诊断中核对实际状态。</p>
        </div>
        <p ng-if="$ctrl.s.only_group">这是单组维护记录，没有备份文件。</p>
        <div class="diag-stack" ng-if="!$ctrl.s.only_group">
        <h3 class="card-title">恢复前检查</h3>
        <p class="form-hint">依据归档时的文件和当前拓扑进行离线检查。请在隔离环境演练恢复，控制台不会加载数据或切换业务。</p>
        <div ng-if="$ctrl.s.issues.length" class="inline-alert inline-alert--warning" role="status">
            <div><p ng-repeat="x in $ctrl.s.issues">{{$ctrl.reason(x)}}</p></div>
        </div>
        <p ng-if="!$ctrl.s.issues.length" class="form-hint">未发现文件格式、时间或 slot 归属异常。</p>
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
        </div>
        <details>
            <summary>采集时拓扑与清单</summary>
            <button class="text-button" ng-click="$ctrl.save()">导出详情 JSON</button>
            <div class="diag-scroll"><table class="diag-table" aria-label="备份拓扑">
                <thead><tr><th>Group</th><th>主库</th><th>副本</th><th>slot 数</th></tr></thead>
                <tbody><tr ng-repeat="g in $ctrl.s.topology.groups"><td>{{g.id}}</td><td>{{g.primary||'—'}}</td><td>{{g.replicas.join('、')||'—'}}</td><td>{{$ctrl.slots[g.id]||0}}</td></tr></tbody>
            </table></div>
        </details>
    </section>`,
    controller:['Api','Format','Confirm','$interval','$window',function(Api,Format,Confirm,$interval,win){
        const c=this,path='/api/topom/rdb-analysis/backups/{xauth}';
        let epoch=0;
        c.size=Format.bytes;
        c.scopePITR={disabled:'未开启',sentinel:'已接入 Sentinel，不适用',check_local:'待核实主库同机、同 PID 空间与 AOF 时间线'};
        c.age=sec=>sec<60?sec+' 秒':sec<3600?Math.floor(sec/60)+' 分钟':(sec/3600).toFixed(1)+' 小时';
        c.ops={coordinated:'协调快照',bgsave:'生成 RDB',rewrite:'重写 AOF',snapshot:'生成并归档',collect:'归档',upload:'上传',verify:'核验',cancel:'取消'};
        c.states={done:'已完成',failed:'失败',partial:'部分完成',review:'待核对',canceled:'已取消',running:'执行中'};
        const reasons={coordination:'缺少部分协调快照记录，请核对各节点状态后重新生成。',pause_unconfirmed:'停写未确认',fork_unconfirmed:'共同停写期间未能确认全部 fork',topology_busy:'拓扑变更中',persistence:'持久化未全部确认，请查看各节点的执行结果。',not_started:'未发起',ok:'已确认',checking:'正在核对',busy:'已有后台操作或状态不明',unknown:'结果未知',rejected:'命令被拒绝',failed:'内核报告失败',aof_disabled:'未启用 AOF',fork_policy:'需要 require-fork 及配置读取权限',stale_export:'导出文件与本次快照不符',changed:'节点或持久化状态已变化',clock:'节点时间异常',lastsave_unavailable:'无法确认上次保存时间',disabled:'备份未启用。请在 Core 配置 backup_enabled 和文件来源。',
            storage:'归档目录或清单不可用，请检查本机磁盘和权限。',source:'来源不可用，检查文件目录或既有 RDB 导出配置。',
            catalog_full:'备份集目录已满，需核对保留期和未上传的文件。',topology:'拓扑缺失、正在变更或与采集时不同。',missing:'有 Group 缺少有效文件。',
            incomplete:'读取未完成',size_limit:'文件或归档总量达到上限',invalid_rdb:'RDB 格式或校验失败',corrupt:'文件缺失或校验失败',
            interrupted:'上次操作中断，请核对实际文件并重新校验。',canceled:'操作已取消，已生成的文件保留。',
            unassigned:'有 slot 未分配或缺少主库。',format:'存在与当前引擎格式不符的快照。',no_crc:'有文件未提供有效 CRC 校验值。',
            time_unknown:'部分文件生成时间不明或异常。',skew:'各组快照生成时间不同，需核对业务一致性。',ownership:'存在 slot 归属与采集拓扑不一致的键。',
            stale:'快照已超过配置的有效期。',s3_incomplete:'尚未确认远端备份集完整。',check_failed:'备份尚未通过全部检查。',
            'invalid or unreadable S3 configuration':'请检查 Core 主机上的 S3 配置文件及权限。',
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
                if(c.v?.restore?.id!==v.restore?.id)c.target='';
                if(!c.restoreID&&v.restore)c.restoreID=v.restore.set_id;
                c.v=v;c.paginate(0);
                c.d=v.readiness;
                c.point=c.d?.point;
                c.lastDrill=c.d?.drills?.find(x=>x.state==='done'&&x.finished_at<=c.d.sampled_unix);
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
        const issues={archive:'归档目录不可读',manifest:'备份集、清单或 slot 表不匹配',isolation:'目标隔离条件不满足',incomplete:'备份不完整或超出预算',ownership:'存在未分配或归属错误的 slot',checksum:'归档校验失败',invalid_rdb:'RDB 解码不完整',generation:'节点身份或配置变化',target_not_idle:'节点版本、复制或持久化状态异常',not_empty:'目标已有数据',target_config:'请检查 codis-enabled、库数、noeviction 和 require-fork',database:'目标逻辑库不可用',index:'slot 索引校验失败',migration:'存在迁移或状态未知',libraries:'目标函数库非空或来源超限',library_drift:'函数库不一致',library_load:'函数库加载失败',write:'写入冲突或未确认',save:'落盘结果未知',count:'键数不匹配',verify:'内容或过期时间不匹配',interrupted:'任务中断，需重新核对',window:'已离开维护窗口',topology_busy:'有拓扑写入正在进行'};
        c.restoreIssue=x=>issues[x]||c.reason(x);
        c.recover=action=>{
            const seq=epoch,v=c.v,check=action==='preflight',stop=action==='stop_restore';
            const q={action,id:check?c.restoreID:v.restore.id};
            if(!stop)q.topology_digest=v.topology_digest;
            if(!check&&!stop)q.confirm=c.target;
            c.busy=true;c.error='';
            const confirm=check?Promise.resolve():Confirm.open({danger:true,title:stop?'停止后续恢复？':'确认写入隔离空集群？',confirmText:stop?'确认停止':'确认写入',
                message:stop?'已有写入会保留，已启动的保存不会终止。':'将逐组写入并落盘。冲突时停止，已写入的数据不会回滚。不会自动切换业务。',
                details:[v.restore_product+' → '+v.target_product,v.restore.set_id,...v.targets.map(g=>'G'+g.id+' · '+g.primary)]});
            return confirm.then(()=>{
                if(seq!==epoch)return;
                return Api.request('PUT',c.product,path,q).then(()=>{if(seq===epoch)return c.load();});
            },angular.noop).catch(e=>{if(seq===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(seq===epoch)c.busy=false;});
        };
        c.persist=action=>{
            const seq=epoch, coordinated=action==='coordinated',all=coordinated||action==='snapshot',group=all?0:c.group;
            const targets=c.v.targets.filter(g=>all||g.id===group);
            const q={action,group,topology_digest:c.v.topology_digest,confirm:coordinated?'PAUSE-WRITES':action.toUpperCase()};
            if(!targets.length||c.busy||c.v.active)return;
            c.busy=true;c.error='';
            return Confirm.open({title:c.ops[action]+'？',danger:true,confirmText:coordinated?'已排空写入，确认暂停':'确认操作',
                message:coordinated?'先停止业务和直连写入并排空在途请求。所有主库将同时生成 RDB，每台暂停写入 '+c.v.pause_ms+' 毫秒，期间新写入可能超时。预留 fork 和磁盘资源。即使取消也要等暂停自动到期。':'操作会产生磁盘 I/O、fork 和写时复制开销。'+(all?'各组独立保存，随后归档。':'仅操作该主库，不生成备份集。')+'取消不会终止内核任务。',
                details:targets.map(g=>'G'+g.id+' · '+g.primary)}).then(()=>{
                    if(seq!==epoch)return;
                    return Api.request('PUT',c.product,path,q).then(v=>{if(seq===epoch){c.page=0;return c.load(v.id);}});
                },angular.noop).catch(e=>{if(seq===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(seq===epoch)c.busy=false;});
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
        c.$onChanges=()=>{c.restoreID=c.target='';c.group=null;c.page=0;c.s=c.v=null;c.load();};
        const timer=$interval(()=>{if(!c.busy&&(c.v?.active||c.s?.state==='running'))c.load();},3000);
        c.$onDestroy=()=>{epoch++;$interval.cancel(timer);};
    }]
});

'use strict';

consoleApp.component('leadershipPage', {
    bindings: {product:'<'},
    template: `
    <div class="diag-stack ha-page">
        <page-header title="Core 高可用" description="核对当前集群的 Master、接管进度与数据面切换条件。"></page-header>
        <header class="card card-header">
            <div>
                <h2 class="card-title">{{$ctrl.product}} · {{$ctrl.summary()}}</h2>
                <p ng-if="$ctrl.v">采样于 {{$ctrl.v.sample_time | date:'HH:mm:ss'}} · 目录版本 {{$ctrl.v.directory_revision}} · 部署版本号 {{$ctrl.v.generation}}</p>
            </div>
            <div class="card-actions">
                <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy || $ctrl.pending">刷新状态</button>
                <button class="button button-primary" ng-if="$ctrl.canSwitch()" ng-click="$ctrl.switchMaster()" ng-disabled="$ctrl.busy || $ctrl.pending">切换 Master</button>
            </div>
        </header>
        <p role="alert" class="inline-alert inline-alert--error" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <p role="status" class="inline-alert" ng-if="$ctrl.notice">{{$ctrl.notice}}</p>
        <loading-skeleton ng-if="$ctrl.busy && !$ctrl.v"></loading-skeleton>
        <div ng-if="$ctrl.v" class="diag-stack">
            <section class="card ha-facts" aria-label="控制面状态">
                <div><span>当前 Master</span><strong>{{$ctrl.v.leader.node_id || '未确认'}}</strong></div>
                <div><span title="每次重新选出 Master 时更新。同一节点再次成为 Master 时也会更新。">选主版本</span><strong>{{$ctrl.v.leader.epoch || '—'}}</strong></div>
                <div><span>Master 接管耗时</span><strong>{{$ctrl.ms($ctrl.v.recovery_ms)}}</strong></div>
                <div><span title="仅允许新建空分组，或删除没有 slot 引用的空分组">空分组增删</span><strong ng-class="{'ha-ok':$ctrl.v.write_ready}">{{$ctrl.v.write_ready?'可用':$ctrl.v.metadata_writes?($ctrl.v.blocked_scopes?'仅限无关联分组':'暂不可用'):'未启用'}}</strong></div>
            </section>
            <p ng-if="!$ctrl.v.blocked_scopes && (!$ctrl.v.leader_ready || $ctrl.v.blocked)" class="inline-alert inline-alert--warning" role="status" title="{{$ctrl.v.blocked}}">
                {{$ctrl.v.blocked ? $ctrl.reason($ctrl.v.blocked) : $ctrl.summary()}} · 请先核对 etcd 可达性、租约与接管后待核对事项。暂停变更，保留锁和原始执行记录。
            </p>
            <p ng-if="$ctrl.v.draining" role="status" class="inline-alert inline-alert--warning">正在等待已提交的任务和通知收尾，暂不派发新任务。请按原操作 ID 核对。</p>
            <section class="card diag-stack" ng-if="$ctrl.v.blocked_scopes">
                <h2 class="card-title">受限范围</h2>
                <p ng-repeat="(id,reason) in $ctrl.v.blocked_scopes.groups">分组 {{id}} · {{$ctrl.reason(reason)}}</p>
                <p>相关 slot 共 {{$ctrl.v.blocked_scopes.slots.length||0}} 个 · 相关入口 {{$ctrl.v.blocked_scopes.proxies.length||0}} 个</p>
                <p ng-if="$ctrl.v.metadata_writes">可通过管理命令增删无关联的空分组。涉及路由及主库的变更仍受限。</p>
            </section>
            <section class="card diag-stack" ng-if="$ctrl.rows.length">
                <h2 class="card-title">状态条件</h2>
                <p ng-if="$ctrl.v.placement_reason">容量试排 · <span title="{{$ctrl.v.placement_reason}}">{{$ctrl.v.placement_message || $ctrl.v.placement_reason}}</span>
                    <span ng-if="$ctrl.v.placement_target">建议接管节点 {{$ctrl.v.placement_target}}</span>
                    <span ng-if="$ctrl.v.reservation_reason" title="{{$ctrl.v.reservation_reason}}">{{$ctrl.v.reservation_message || $ctrl.v.reservation_reason}}</span>
                </p>
                <p ng-if="$ctrl.v.rebalance_masters && !$ctrl.v.placement_compatible" class="inline-alert inline-alert--warning">暂不能迁出 Master。请核对全部候选节点的版本、启用配置和探测结果。</p>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="状态条件">
                        <thead><tr><th>检查项</th><th>结论</th><th>核对建议</th><th>依据</th><th>采样 / 最近变化</th></tr></thead>
                        <tbody><tr ng-repeat="r in $ctrl.rows track by $index">
                            <td>{{r.label}}<span ng-if="r.type==='proxy_routes'"> · {{r.confirmed}} / {{r.required}}</span></td>
                            <td ng-class="{'ha-ok':r.status==='true'}">{{r.state}}</td><td title="{{r.reason}}">{{r.advice}}</td>
                            <td>{{r.origin}}<span ng-if="r.revision"> · {{r.revision}}</span></td>
                            <td>{{r.sampled_ms ? (r.sampled_ms | date:'HH:mm:ss') : '—'}} / {{r.changed_ms ? (r.changed_ms | date:'MM-dd HH:mm:ss') : '—'}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <p ng-if="$ctrl.v.applied_revision < $ctrl.v.confirmed_revision">本机视图版本 {{$ctrl.v.applied_revision}}，已确认版本 {{$ctrl.v.confirmed_revision}}。请等待重新核对。</p>
            </section>
            <section class="card diag-stack" ng-if="$ctrl.features.length">
                <h2 class="card-title">能力与准入条件</h2>
                <p>本页显示当前 Core 的配置。执行时仍会核对参与方和资源，试验能力须按升级说明检查。</p>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="能力与准入条件">
                        <thead><tr><th>能力</th><th>版本支持</th><th>配置</th><th>运行条件</th></tr></thead>
                        <tbody><tr ng-repeat="f in $ctrl.features track by $index">
                            <td title="{{f.name}}">{{f.title}}</td><td>{{f.support}}</td><td>{{f.intent}}</td>
                            <td title="{{f.reason}}">{{f.check}} · {{f.advice}}</td>
                        </tr></tbody>
                    </table>
                </div>
            </section>
            <div class="ha-columns">
                <section class="card diag-stack">
                    <h2 class="card-title">Core 节点</h2>
                    <div class="diag-scroll">
                        <table class="diag-table" aria-label="候选节点">
                            <thead><tr><th>节点</th><th>管理地址</th><th>节点角色</th><th>就绪探测</th></tr></thead>
                            <tbody><tr ng-repeat="(name,addr) in $ctrl.v.candidates">
                                <td>{{name}}</td><td><code>{{addr}}</code></td>
                                <td ng-class="{'ha-ok':name===$ctrl.v.leader.node_id}">{{name===$ctrl.v.leader.node_id?'Master':$ctrl.v.leader.epoch?'备节点':'候选节点'}}</td>
                                <td title="{{$ctrl.probes[name].advice}}">{{$ctrl.probes[name].state || ($ctrl.v.candidate_ready[name]?'已就绪':'未确认')}}<span ng-if="name===$ctrl.v.maintenance_node"> · 维护中</span></td>
                            </tr></tbody>
                        </table>
                    </div>
                    <p>就绪探测来自当前 Core 对各节点的健康检查。未确认时请检查管理网络和证书。</p>
                </section>
                <section class="card diag-stack">
                    <h2 class="card-title">Master 状态检查</h2>
                    <div class="ha-line"><span>距上次续租 / 超时阈值</span><b>{{$ctrl.ms($ctrl.v.lease_age_ms)}} / {{$ctrl.ms($ctrl.v.renew_deadline_ms)}}</b></div>
                    <div class="ha-line"><span>距上次确认 Master 身份</span><b>{{$ctrl.ms($ctrl.v.ownership_age_ms)}}</b></div>
                    <div class="ha-line"><span>距上次自检或恢复进展</span><b>{{$ctrl.ms($ctrl.v.progress_age_ms)}}</b></div>
                    <div class="ha-line"><span>本节点上次退出 Master 的原因（{{$ctrl.v.node_id}}，仅本次启动后）</span><b title="{{$ctrl.v.last_loss}}">{{$ctrl.reason($ctrl.v.last_loss)}}</b></div>
                    <div class="ha-line" ng-repeat="item in $ctrl.v.history.previous | limitTo:3">
                        <span>选主版本 {{item.epoch}} · {{item.node_id}}</span><b>{{$ctrl.reason(item.reason)}}</b>
                    </div>
                    <p ng-if="$ctrl.v.history_unavailable || $ctrl.v.history.truncated">切换记录不完整，请结合各节点日志核对。</p>
                    <div class="ha-line"><span>集群 ID</span><code>{{$ctrl.v.cluster_id}}</code></div>
                </section>
            </div>
            <section class="card diag-stack">
                <div class="ha-line"><h2 class="card-title">数据面故障切换</h2><b>{{$ctrl.mode[$ctrl.v.failover_mode] || '未确认'}}</b></div>
                <p ng-if="$ctrl.v.failover_mode!=='auto'">当前策略不会自动提升数据节点。切换 Master 只影响控制面。</p>
                <p ng-if="$ctrl.v.failover.blocked || $ctrl.v.failover.operation_id"><span ng-if="$ctrl.v.failover.phase" title="{{$ctrl.v.failover.phase}}">阶段 {{$ctrl.phase($ctrl.v.failover.phase)}} · </span><span title="{{$ctrl.v.failover.blocked}}">{{$ctrl.v.failover.blocked ? $ctrl.reason($ctrl.v.failover.blocked) : '正在核对'}}</span><span ng-if="$ctrl.v.failover.operation_id"> · 操作 ID {{$ctrl.v.failover.operation_id}}</span></p>
                <div ng-if="$ctrl.v.failover.groups.length" class="diag-scroll">
                    <table class="diag-table" aria-label="分组切换检查结果"><thead><tr><th>分组</th><th>候选副本</th><th>检查结果</th></tr></thead>
                        <tbody><tr ng-repeat="g in $ctrl.v.failover.groups"><td>{{g.group}}</td><td>{{g.candidate||'—'}}</td><td title="{{g.reason}}">{{$ctrl.reason(g.reason)}}</td></tr></tbody>
                    </table>
                </div>
            </section>
            <section ng-if="$ctrl.v.shared_tasks" class="card diag-stack">
                <div class="ha-line"><h2 class="card-title">接管后待核对事项</h2>
                    <button class="button button-secondary" ng-if="$ctrl.tasks" ng-click="$ctrl.goTasks()">查看执行记录</button>
                </div>
                <p ng-if="!$ctrl.v.shared_tasks">当前集群未启用共享任务。</p>
                <p ng-if="$ctrl.v.shared_tasks && $ctrl.admin && !$ctrl.recovery && !$ctrl.error">暂未获取当前 Master 的接管后待核对事项。</p>
                <p ng-if="$ctrl.recovery">待核对操作 {{$ctrl.recovery.restrictions.length||0}} 项 · 待核对的执行记录 {{$ctrl.reviews}} 条 · 待分配 slot {{$ctrl.recovery.pending_assignments||0}} 个</p>
                <div class="ha-line" ng-repeat="r in $ctrl.recovery.restrictions">
                    <span><code>{{r.id}}</code> · <span title="{{r.reason}}">{{$ctrl.reason(r.reason)}}</span> · 原执行节点 {{$ctrl.record(r).origin_node || '未知'}} <span ng-if="r.file_status" title="{{r.file_status}}">{{$ctrl.reason(r.file_status)}}</span></span>
                    <button class="button button-secondary" ng-disabled="$ctrl.busy || $ctrl.pending" ng-if="$ctrl.admin && $ctrl.record(r).epoch < $ctrl.v.leader.epoch" ng-click="$ctrl.ack(r)">核对并归档</button>
                </div>
                <p ng-if="$ctrl.audit.truncated" role="status" class="inline-alert inline-alert--warning">早期审计记录已截断。完整历史请查外部审计存档。</p>
                <div ng-if="$ctrl.audit" class="diag-scroll">
                    <table class="diag-table" aria-label="最近操作"><thead><tr><th>序号</th><th>时间</th><th>节点 / 选主版本</th><th>操作人</th><th>动作</th><th>对象</th></tr></thead>
                        <tbody><tr ng-repeat="e in $ctrl.audit.events | orderBy:'-seq' | limitTo:12">
                            <td>{{e.seq}}</td><td>{{e.at*1000 | date:'MM-dd HH:mm:ss'}}</td><td>{{e.node}} / {{e.epoch}}</td><td>{{e.actor}}</td><td title="{{e.action}}">{{$ctrl.action(e.action)}}</td><td>{{e.object}}</td>
                        </tr></tbody>
                    </table>
                    <p ng-if="!$ctrl.audit.events.length">暂无共享操作记录</p>
                </div>
                <p ng-if="$ctrl.v.shared_tasks && !$ctrl.admin">仅管理员可查看接管后待核对事项。管理员和审计员可查看操作记录。</p>
            </section>
        </div>
    </div>`,
    controller:['Api','Confirm','Router','$interval','$q','$scope',function(Api,Confirm,Router,$interval,$q,scope){
        const c=this;
        let seq=0;
        c.mode={off:'已关闭',observe:'仅观察',auto:'自动切换'};
        c.mock=Api.isMock();
        const reasons={capacity_relocation:'迁出 Master 以腾出接管容量',reserving_capacity:'正在预留接管容量',
            maintenance_drain_timeout:'节点维护排空超时',handoff_timeout:'排空超时，原 Master 已退出',handoff_unconfirmed:'排空结果待核对',maintenance:'节点维护',released:'正常交回',unconfirmed:'未取得退出原因',
            restricted_resources:'部分资源受限',proxy_stop_invalid:'停服证明不匹配',all_proxies_stopped:'全部 Proxy 已停服',
            step_down:'手动切换 Master',lease_deadline:'续租超时',kv_deadline:'Master 身份校验超时',
            progress_deadline:'自检或恢复进度超时',ownership_changed:'本节点已停止担任 Master',phase_uncertain:'无法确认 Master 状态',
            invalid_runtime:'运行配置异常',snapshot_or_binding_invalid:'拓扑快照或资源绑定异常',
            task_record_invalid:'共享任务记录异常',failover_record_invalid:'故障切换记录异常',
            recovery_record_invalid:'恢复记录无效',snapshot_invalid:'拓扑快照无效',sentinel_authority:'检测到 Sentinel 正在管理数据节点',
            pending_control_operation:'有尚未结束的管理操作',pending_slot_selection:'仍有 slot 等待分配',unresolved_operation:'有操作结果待确认',
            invalid_slot:'slot 记录无效',incomplete_slot_table:'slot 表不完整',empty_slot_table:'slot 表为空',
            migration_review_required:'请核实迁移结果',unstable_slot:'slot 分配尚未稳定',unstable_group:'分组状态尚未稳定',
            pending_replication:'复制操作尚未结束',server_ownership_mismatch:'数据节点与登记信息不符',
            proxy_ownership_mismatch:'Proxy 与登记信息不符',binding_mismatch:'资源绑定不匹配',
            server_unreachable:'无法连接数据节点',server_identity_changed:'数据节点的进程标识已变化',replication_changed:'复制关系已变化',
            proxy_unverified:'尚未核实 Proxy 状态',proxy_fence_pending:'Proxy 隔离待确认',unstable_route:'路由尚未稳定',
            proxy_receipt_pending:'等待 Proxy 确认',proxy_not_online:'Proxy 未上线',
            no_candidate:'未找到符合条件的副本',empty_group:'分组为空',probe_inconclusive:'无法确认主库状态',
            healthy:'主库正常',primary_changed:'主库角色、加载状态或进程标识异常',replica_unconfirmed:'无法确认副本状态',
            replica_changed:'副本角色、复制源或进程标识已变化',primary_still_linked:'副本仍连接原主库',
            history_conflict:'副本的复制历史不一致',replica_too_old:'副本与主库断开时间超过上限',candidate:'已找到候选副本',
            authority_conflict:'存在冲突的高可用配置',server_unprotected:'数据节点未满足切换保护条件',
            migration_pending:'迁移尚未结束',entry_unconfirmed:'尚未确认全部 Proxy 的状态',fence_unavailable:'隔离服务不可用',
            promotion_pending:'主库切换尚未完成',leadership_uncertain:'无法确认当前 Master',promotion_conflict:'主库切换记录冲突',
            drain_pending:'尚未确认所有 Proxy 已处理完已有请求',fence_reclaim_required:'需要重新确认隔离权限',
            pre_fence_unconfirmed:'隔离前检查尚未通过',fence_result_unknown:'隔离结果未知',
            fenced_but_not_promoted:'原主库已隔离，尚未确认副本提升结果',submission_unknown:'无法确认提升请求是否已提交',
            role_or_fence_unconfirmed:'节点角色或隔离状态待确认',route_unconfirmed:'尚未确认路由',release_pending:'等待恢复流量',
            invalid_failover_phase:'切换阶段无效',rejoin_pending:'等待原主库重新加入',rejoin_conflict:'原主库重新加入时发生冲突',
            rejoin_verifying:'正在检查原主库能否重新加入',fence_reclaimed:'已重新取得隔离权限',
            old_writer_unknown:'无法确认原主库是否仍可写入',old_writer_unknown_freeze_pending:'原主库写入状态未知，等待暂停流量',
            target_receipts_required:'请核实目标节点的执行结果',worker_and_destination_unverified:'尚未确认迁移进程状态和目标端写入结果',
            maintenance_and_files_unverified:'尚未核实维护状态和文件',deployment_and_boot_unverified:'尚未核实部署结果和进程启动标识',
            origin_only:'文件仅可在原执行节点查看',origin_unknown:'原执行节点未知'};
        const phases={Preparing:'准备切换',EntryFrozen:'已暂停入口流量',OldPrimaryFenced:'原主库已隔离',
            PromotionPermitted:'已允许提升副本',PromotionPossiblySubmitted:'提升请求可能已提交',RoleConfirmed:'已确认主库角色',
            RouteConfirmed:'已确认路由',Completed:'切换已完成'};
        const actions={'step-down':'切换 Master','term/start':'Master 接管','recovery/ack':'归档操作记录',
            'group/create':'新建空分组','group/remove':'删除空分组',
            'task/create':'创建任务','task/replace':'更新任务计划','task/cancel':'取消任务','task/ack':'归档执行记录',
            'cancel/not_sent':'取消未发送的任务','notify/submit':'提交通知','notify/confirmed':'已确认通知结果',
            'notify/unknown':'通知结果未知',claimed:'领取任务',reclaim:'重新领取任务',submitted:'提交任务',skipped:'跳过任务',
            succeeded:'执行成功',failed:'执行失败',review:'等待核实结果'};
        c.phase=value=>Object.hasOwn(phases,value)?phases[value]:value;
        c.action=value=>Object.hasOwn(actions,value)?actions[value]:value;
        c.reason=value=>Object.hasOwn(reasons,value)?reasons[value]:value||'本次启动后暂无记录';
        c.ms=v=>Number.isFinite(v)?v+' ms':'—';
        c.summary=()=>!c.v?'等待采样':!c.v.confirmed?'Master 未确认':!c.v.leader?.epoch?'暂无 Master':
            c.v.draining?'正在排空':c.v.leader_ready?(confirmedReady()?'Master 就绪':'接管状态未知'):c.v.leader.phase==='degraded'?'部分资源受限':c.v.leader.phase==='recovery_only'?'正在恢复，部分操作受限':'接管中';
        const names={master:'Master 身份',takeover:'接管就绪',empty_groups:'空分组增删',proxy_routes:'Proxy 路由确认',candidate:'候选节点'};
        const sources={etcd:'协调器',controller:'接管检查',proxy_receipt:'入口回执',node_probe:'节点探测'};
        const states={true:'已满足',false:'未满足',unknown:'未知',disabled:'未启用'};
        c.present=r=>{
            const known=Object.hasOwn(states,r.status) && Object.hasOwn(names,r.type);
            return {...r,label:Object.hasOwn(names,r.type)?names[r.type]:r.type,
                state:known?states[r.status]:'未知',status:known?r.status:'unknown',
                origin:Object.hasOwn(sources,r.source)?sources[r.source]:r.source,
                advice:known && r.message?r.message:'请核对版本和状态 · '+[r.type,r.status,r.reason].filter(Boolean).join(' / ')};
        };
        const featureNames={online_slot_moves:'在线 slot 迁移',rebalance_masters:'Master 迁出',shared_tasks:'共享任务',failover_mode:'主库切换'};
        const checks={disabled:'未启用',blocked:'暂不满足',required:'待核对',observe:'仅观察'};
        const intents={true:'已启用',false:'未启用',...c.mode};
        c.feature=f=>{
            const known=Object.hasOwn(featureNames,f.name) && f.stage==='experimental' && f.supported===true &&
                Object.hasOwn(checks,f.check) && Object.hasOwn(intents,f.intent);
            return {name:f.name,title:Object.hasOwn(featureNames,f.name)?featureNames[f.name]:f.name,
                support:known?'支持 · 试验':f.supported===false?'不支持':'未确认',
                intent:Object.hasOwn(intents,f.intent)?intents[f.intent]:'未知',check:known?checks[f.check]:'未知',
                reason:f.reason,advice:known && f.message?f.message:'请核对版本和配置 · '+[f.check,f.reason].filter(Boolean).join(' / ')};
        };
        const clear=()=>{c.v=c.recovery=c.audit=null;c.rows=[];c.features=[];c.probes=Object.create(null);c.reviews=0;};
        const access=()=>{
            const role=Api.role(c.product);
            c.admin=role==='admin';c.auditor=role==='auditor';c.tasks=['admin','operator','dba'].includes(role);
            if(!c.admin)c.recovery=null;
            if(!c.admin && !c.auditor)c.audit=null;
            return role;
        };
        const confirmedReady=()=>!Array.isArray(c.v.conditions) || ['master','takeover'].every(k=>{
            const matching=c.rows.filter(r=>r.type===k);
            return matching.length===1 && matching[0].status==='true';
        });
        c.canSwitch=()=>c.admin && !c.mock && c.v?.confirmed && c.v?.leader_ready && !c.v.draining && c.v.leader?.epoch>0 && confirmedReady();
        c.record=r=>c.recovery?.operations?.entries?.[r.id];
        c.goTasks=()=>Router.go(c.product,'tasks');
        c.load=()=>{
            const id=++seq,product=c.product,role=access();
            if(!role){clear();c.error='当前账号没有此集群的权限';c.busy=false;return;}
            c.busy=true;
            const read=path=>Api.request('GET',product,'/api/topom/'+path+'/{xauth}');
            return read('leadership/overview').then(v=>{
                if(id!==seq)return;
                if(v?.cluster_name!==product || !v.cluster_id)throw {data:{message:'当前 Core 不支持多节点视图'}};
                if(role!==Api.role(product)){clear();access();return;}
                clear();c.v=v;c.error='';
                if(Array.isArray(v.features))c.features=v.features.filter(Boolean).map(c.feature);
                for(const item of Array.isArray(v.conditions)?v.conditions:[]){
                    if(!item || item.cluster_id!==v.cluster_id || item.generation!==v.generation || item.type!=='candidate' && item.epoch!==(v.leader?.epoch||0))continue;
                    const r=c.present(item);
                    if(r.type==='candidate')c.probes[r.object]=r;else c.rows.push(r);
                }
                if(!v.shared_tasks || !v.confirmed || !v.leader?.epoch)return;
                const extra=[];
                if(c.admin)extra.push(read('recovery').then(r=>{
                    if(id!==seq || role!==Api.role(product) || r.local_epoch!==v.leader.epoch || !r.owner_confirmed ||
                        r.cluster_id && r.cluster_id!==v.cluster_id || r.generation && r.generation!==v.generation)return;
                    c.recovery=r;
                    c.reviews=(r.shared_tasks?.windows||[]).filter(w=>w.state==='review'||w.notification?.state==='unknown').length;
                }));
                if(c.admin || c.auditor)extra.push(read('audit/operations').then(a=>{
                    if(id===seq && role===Api.role(product) && a.cluster_id===v.cluster_id && a.generation===v.generation)c.audit=a;
                }));
                return $q.all(extra).catch(e=>{if(id===seq){
                    if(e.status===403 || e.status===401){seq++;clear();access();c.busy=false;}
                    c.error='接管或审计记录暂不可用 · '+Api.errorMessage(e);
                }});
            }).catch(e=>{
                if(id!==seq)return;
                clear();
                c.error=e.status===404 || Api.isMock()?'此视图需要使用 ManagedLease 的 Core。':Api.errorMessage(e);
            }).finally(()=>{if(id===seq)c.busy=false;});
        };
        c.change=(title,message,details,path,body)=>{
            const id=seq;
            if(access()!=='admin' || c.mock || c.busy || c.pending || !c.v || c.v.cluster_name!==c.product ||
                path==='leadership/step-down' && !c.canSwitch())return;
            c.pending=true;c.notice='';
            return Confirm.open({title,message,details,confirmText:path==='recovery/ack'?'我已核实，确认归档':'确认操作',danger:true}).then(()=>{
                if(id!==seq || access()!=='admin' || c.v?.cluster_name!==c.product)return;
                return Api.request('PUT',c.product,'/api/topom/'+path+'/{xauth}',body).then(()=>{
                    if(id===seq)c.notice='操作已受理，请查看当前 Master 和操作记录。';
                },e=>{if(id===seq)c.notice=Api.errorMessage(e)+'。请先查看当前 Master 和操作记录，避免重复提交。';});
            },angular.noop).finally(()=>{if(id===seq){c.pending=false;c.load();}});
        };
        c.switchMaster=()=>c.change('确认切换 Master？','系统将重新选主，期间管理写入会短暂中断。完成后 Master 仍可能是当前节点。',['当前 Master '+c.v.node_id,'选主版本 '+c.v.leader.epoch],
            'leadership/step-down',{expected_epoch:c.v.leader.epoch,confirm:true});
        c.ack=r=>{
            const x=c.record(r);
            c.change('确认归档这条操作记录？','请先确认原执行节点已隔离，并核实目标端的执行结果。归档保留原始结果，不重发操作，也不会解除维护锁。',
                [x.id,x.origin_node||'原执行节点未知','原选主版本 '+x.epoch+' · 记录版本 '+x.version],'recovery/ack',{operation_id:x.id,epoch:x.epoch,version:x.version});
        };
        c.$onChanges=()=>{
            clear();c.pending=false;c.error=c.notice='';c.load();
        };
        const refresh=()=>{if(!c.busy && !c.pending)c.load();};
        const timer=$interval(refresh,5000);
        scope.$on('cluster:refreshRequested',(_,v)=>{if(v?.product===c.product)refresh();});
        c.$onDestroy=()=>{seq++;$interval.cancel(timer);};
    }]
});

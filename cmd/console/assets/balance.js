'use strict';

consoleApp.component('balancePanel',{
    bindings:{product:'<',onQueued:'&'},
    template:`
    <section class="card diag-stack" aria-label="智能均衡">
        <header class="card-header">
            <div><h2 class="card-title">智能均衡</h2>
                <p>按当前负载模拟有限次迁移 slot。默认的自动 Rebalance 仍按 slot 数执行。Group 权重未填时按 1 计算。</p>
            </div>
        </header>
        <form name="options" ng-submit="options.$valid && $ctrl.preview()" class="diag-stack">
            <div class="diag-controls">
                <label class="form-label">均衡依据<select class="form-control" aria-label="均衡依据" ng-model="$ctrl.q.mode" ng-change="$ctrl.clear()">
                    <option value="qps">键访问 QPS</option><option value="bandwidth">可按 slot 统计的流量</option><option value="weighted">按规格加权 slot 数</option>
                    <option value="capacity">内存容量</option><option value="composite">综合负载与迁移成本</option>
                </select></label>
                <label class="form-label">单轮 slot 数上限<input type="number" class="form-control" required min="1" max="64" ng-model="$ctrl.q.limit" ng-change="$ctrl.clear()"></label>
                <label class="form-label">Group 权重<input class="form-control" maxlength="4096" ng-model="$ctrl.q.weights" placeholder="1:2,2:1" ng-change="$ctrl.clear()"></label>
                <button type="submit" class="button button-primary" ng-disabled="$ctrl.busy||options.$invalid">计算建议</button>
            </div>
            <p class="form-hint">权重按 Group 编号和相对规格填写，用英文逗号分隔。键访问按每个键计数，流量只统计能确定所属 slot 的协议字节。优先减少加权偏差，不拆分单个 slot。</p>
        </form>
        <p ng-if="$ctrl.queued" class="inline-alert inline-alert--info" role="status">已提交 {{$ctrl.queued}} 个 slot。请在下方迁移任务列表核对实际进展。</p>
        <div class="diag-controls">
            <button class="button button-secondary" ng-disabled="$ctrl.busy||$ctrl.checking" ng-click="$ctrl.checkEffect()">核对上次均衡效果</button>
            <span role="status" ng-if="$ctrl.effect">{{$ctrl.effects[$ctrl.effect.status]}} <b ng-if="$ctrl.effect.total">{{$ctrl.effect.completed}} / {{$ctrl.effect.total}} 个 slot</b></span>
        </div>
        <div class="diag-scroll" ng-if="$ctrl.effect.groups.length">
            <p class="form-hint">按迁移前 → 预期 → 当前的顺序展示。只保留本次 Core 进程内最近的智能均衡计划。</p>
            <table class="diag-table" aria-label="slot 迁移前后效果">
                <thead><tr><th>Group</th><th>slot 数</th><th>内存占用</th><th ng-if="$ctrl.effect.traffic">键访问 / 秒</th><th ng-if="$ctrl.effect.traffic">流量 / 秒</th></tr></thead>
                <tbody><tr ng-repeat="g in $ctrl.effect.groups"><td>{{g.id}}</td>
                    <td>{{g.before.slots}} → {{g.expected.slots}} → {{g.current.slots}}</td>
                    <td>{{$ctrl.size(g.before.memory_bytes)}} → {{$ctrl.size(g.expected.memory_bytes)}} → {{g.memory_ready?$ctrl.size(g.current.memory_bytes):'—'}}</td>
                    <td ng-if="$ctrl.effect.traffic">{{g.before.qps|number:1}} → {{g.expected.qps|number:1}} → {{g.current.qps|number:1}}</td>
                    <td ng-if="$ctrl.effect.traffic">{{$ctrl.size(g.before.bytes_per_second)}} → {{$ctrl.size(g.expected.bytes_per_second)}} → {{$ctrl.size(g.current.bytes_per_second)}}</td>
                </tr></tbody>
            </table>
        </div>
        <loading-skeleton ng-if="$ctrl.busy"></loading-skeleton>
        <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
        <div class="diag-stack" ng-if="$ctrl.view && !$ctrl.busy">
            <p ng-if="$ctrl.view.status!=='ready'" role="status" class="inline-alert inline-alert--warning">{{$ctrl.status[$ctrl.view.status]}}</p>
            <div class="diag-outcomes" ng-if="$ctrl.view.capture">
                <span>响应 <b>{{$ctrl.view.responded}} / {{$ctrl.view.proxies}} 台</b></span><span>窗口 <b>{{$ctrl.view.seconds|number:1}} 秒</b></span>
                <span>无法按 slot 统计的流量 <b>{{$ctrl.size($ctrl.view.unassigned_bps)}} / 秒</b></span>
            </div>
            <div class="diag-scroll" ng-if="$ctrl.view.evidence.length">
                <table class="diag-table" aria-label="slot 容量依据">
                    <thead><tr><th>Group</th><th>当前已用 / 上限</th><th>RDB 生成时间</th><th>核对结果</th></tr></thead>
                    <tbody><tr ng-repeat="r in $ctrl.view.evidence">
                        <td>{{r.id}}</td><td>{{r.used_bytes?$ctrl.size(r.used_bytes):'—'}} / {{r.capacity_bytes?$ctrl.size(r.capacity_bytes):'—'}}</td>
                        <td>{{r.snapshot_at?(r.snapshot_at*1000|date:'yyyy-MM-dd HH:mm:ss'):'—'}}</td><td>{{$ctrl.evidence[r.state]||r.state}}</td>
                    </tr></tbody>
                </table>
                <p class="form-hint">读取当前主库已有的完整远端 RDB 分析，按主库数据集内存校准。不同组快照时间可能不同，迁移量仅为内存估算。</p>
            </div>
            <div class="diag-stack" ng-if="$ctrl.plan">
                <div class="diag-outcomes"><span>建议迁移 slot <b>{{$ctrl.plan.moves.length}}</b></span>
                    <span ng-if="$ctrl.plan.has_capacity">预计迁移 <b>{{$ctrl.size($ctrl.plan.transfer_bytes)}}</b></span>
                    <span>最高目标负载比 <b>{{$ctrl.plan.before_peak|number:2}} → {{$ctrl.plan.after_peak|number:2}}</b></span>
                    <span>加权偏差 <b>{{$ctrl.plan.before_score|number:4}} → {{$ctrl.plan.after_score|number:4}}</b></span>
                </div>
                <p class="inline-alert inline-alert--warning" ng-if="$ctrl.plan.dominant_slot!=null">
                    slot {{$ctrl.plan.dominant_slot}} 的负载超过最大单组目标。迁移 slot 无法拆开一个热点，请评估缓存或业务拆分。
                    <span ng-if="$ctrl.view.hot_key_slot!=null">抽样显示单键可能占该 slot 一半以上负载。</span>
                </p>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="预计负载变动">
                        <thead><tr><th>Group</th><th>权重</th><th>{{$ctrl.plan.mode==='composite'?'目标内存':'目标值'}}</th><th>slot 数</th><th ng-if="$ctrl.plan.has_capacity">预计内存</th><th ng-if="$ctrl.traffic()">键访问 / 秒</th><th ng-if="$ctrl.traffic()">可按 slot 统计的流量 / 秒</th></tr></thead>
                        <tbody><tr ng-repeat="g in $ctrl.plan.groups">
                            <td>{{g.id}}</td><td>{{g.weight}}</td><td>{{$ctrl.target(g.target)}}</td>
                            <td>{{g.before.slots}} → {{g.after.slots}}</td>
                            <td ng-if="$ctrl.plan.has_capacity">{{$ctrl.size(g.before.memory_bytes)}} → {{$ctrl.size(g.after.memory_bytes)}}</td>
                            <td ng-if="$ctrl.traffic()">{{g.before.qps|number:1}} → {{g.after.qps|number:1}}</td>
                            <td ng-if="$ctrl.traffic()">{{$ctrl.size(g.before.bytes_per_second)}} → {{$ctrl.size(g.after.bytes_per_second)}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <p ng-if="!$ctrl.plan.moves.length">在当前约束下没有进一步降低偏差的单个 slot 移动。</p>
                <div class="diag-scroll" ng-if="$ctrl.plan.moves.length">
                    <table class="diag-table" aria-label="建议迁移明细">
                        <thead><tr><th>顺序</th><th>slot</th><th>来源 → 目标</th><th ng-if="$ctrl.plan.has_capacity">预计迁移</th><th ng-if="$ctrl.traffic()">键访问 / 秒</th><th ng-if="$ctrl.traffic()">可按 slot 统计的流量 / 秒</th></tr></thead>
                        <tbody><tr ng-repeat="m in $ctrl.plan.moves">
                            <td>{{$index+1}}</td><td>{{m.slot}}</td><td>{{m.from}} → {{m.to}}</td><td ng-if="$ctrl.plan.has_capacity">{{$ctrl.size(m.memory_bytes)}}</td>
                            <td ng-if="$ctrl.traffic()">{{m.qps|number:1}}</td><td ng-if="$ctrl.traffic()">{{$ctrl.size(m.bytes_per_second)}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <p class="form-hint" ng-if="!$ctrl.plan.has_capacity">仅提供建议。需各组容量核对通过才能提交。</p>
                <div class="diag-controls" ng-if="$ctrl.view.ticket && $ctrl.canSubmit">
                    <button type="button" class="button button-primary" ng-disabled="$ctrl.busy" ng-click="$ctrl.submit()">核对并提交 slot 迁移</button>
                    <span>凭据将在 {{$ctrl.view.expires*1000|date:'HH:mm:ss'}} 到期。提交时重新计算，计划变化须重新预览。</span>
                </div>
            </div>
        </div>
    </section>`,
    controller:['Api','Format','Confirm',function(Api,Format,Confirm){
        const c=this;
        let epoch=0;
        c.size=n=>Format.bytes(Math.round(n));
        c.traffic=()=>['qps','bandwidth','composite'].includes(c.plan?.mode);
        c.target=n=>['bandwidth','capacity','composite'].includes(c.plan.mode)?c.size(n):n.toFixed(2);
        c.evidence={stats:'缺少可信主库采样',ready:'通过',age:'快照过旧或时间未知',restart:'主库已重启',missing:'缺少当前主库完整远端分析',
            keys_drift:'键数变化过大',memory_drift:'内存变化过大',ownership:'存在跨组 slot',dataset:'数据集大小未知',inconsistent:'统计不一致'};
        c.status={sizes_required:'需要补齐下列容量依据。请在 RDB 数据分析中拉取主库已有快照。',incomplete:'缺少完整流量样本。请到在线诊断开启全部 Proxy 的同批流量采集，并核对采样覆盖与拓扑。',warming:'采集窗口不足 10 秒，稍后重新计算。',empty:'该窗口没有相应负载。',topology:'请核对全部 slot 已分配、至少两个有效 Group、成员同步及维护状态。'};
        c.clear=()=>{epoch++;c.checking=false;c.effect=null;c.queued=0;c.view=c.plan=null;c.busy=false;c.error='';};
        c.preview=()=>{
            c.clear();
            const id=epoch;
            const seen=new Set();
            for(const part of c.q.weights?c.q.weights.split(','):[]){
                const [group,weight]=part.trim().split(':');
                if(!/^[1-9][0-9]{0,3}:[1-9][0-9]{0,3}$/.test(part.trim())||Number(weight)>1000||seen.has(group)){
                    c.error='权重格式如 1:2,2:1。每组仅填一次，权重范围 1 至 1000。';return;
                }
                seen.add(group);
            }
            c.busy=true;
            return Api.request('GET',c.product,'/api/topom/monitor/balance/{xauth}?'+new URLSearchParams(c.q)).then(v=>{
                if(id===epoch){c.view=v;c.plan=v.plan;}
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.effects={missing:'当前进程没有已提交的智能计划。',moving:'正在迁移',changed:'拓扑或动作不匹配，需人工核对。',ready:'已完成',stats:'等待最新的主库样本。',sampling:'请重新开启同批流量诊断并采集至少 10 秒。'};
        c.checkEffect=()=>{
            c.checking=true;c.error='';
            const id=epoch;
            return Api.request('GET',c.product,'/api/topom/monitor/balance-effect/{xauth}').then(v=>{
                if(id===epoch)c.effect=v;
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.checking=false;});
        };
        c.submit=()=>{
            if(c.busy||!c.canSubmit||!c.view?.ticket)return;
            const {plan,ticket}=c.view,id=epoch;
            c.busy=true;
            return Confirm.open({title:'提交智能均衡计划？',message:'将向现有迁移队列提交 '+plan.moves.length+' 个 slot，预计迁移 '+c.size(plan.transfer_bytes)+'。实际数据量可能变化。',
                details:plan.moves.map(m=>'slot '+m.slot+'　Group '+m.from+' → '+m.to+'　'+c.size(m.memory_bytes)),danger:true,confirmText:'确认提交 slot 迁移'})
                .then(()=>{
                    if(id!==epoch)return;
                    c.view.ticket=null;
                    return Api.request('PUT',c.product,'/api/topom/slots/smart-balance/{xauth}',{ticket}).then(v=>{
                        if(id!==epoch)return;
                        c.queued=v.plan.moves.length;c.effect=c.view=c.plan=null;c.onQueued();
                    }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e)+'。请先检查原有 slot 迁移任务，再重新计算建议。';});
                },angular.noop).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.$onChanges=()=>{c.clear();c.canSubmit=['admin','dba'].includes(Api.role(c.product));c.q={mode:'qps',limit:8,weights:''};};
        c.$onDestroy=()=>{epoch++;};
    }]
});

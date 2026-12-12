'use strict';

dashboard.component('balancePanel',{
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack" aria-label="智能均衡">
        <header class="card-header">
            <div><h2 class="card-title">智能均衡</h2>
                <p>按当前负载模拟有限次迁槽。默认的自动 Rebalance 仍按槽数执行。Group 权重未填时按 1 计算。</p>
            </div>
        </header>
        <form name="options" ng-submit="options.$valid && $ctrl.preview()" class="diag-stack">
            <div class="diag-controls">
                <label class="form-label">均衡依据<select class="form-control" aria-label="均衡依据" ng-model="$ctrl.q.mode" ng-change="$ctrl.clear()">
                    <option value="qps">键访问 QPS</option><option value="bandwidth">可归属流量</option><option value="weighted">按规格加权槽数</option>
                </select></label>
                <label class="form-label">单轮槽数上限<input type="number" class="form-control" required min="1" max="64" ng-model="$ctrl.q.limit" ng-change="$ctrl.clear()"></label>
                <label class="form-label">Group 权重<input class="form-control" maxlength="4096" ng-model="$ctrl.q.weights" placeholder="1:2,2:1" ng-change="$ctrl.clear()"></label>
                <button type="submit" class="button button-primary" ng-disabled="$ctrl.busy||options.$invalid">计算建议</button>
            </div>
            <p class="form-hint">权重按 Group 编号和相对规格填写，用英文逗号分隔。键访问按每个键计数，流量只含可归属的协议字节。优先减少加权偏差，不拆分单槽。</p>
        </form>
        <loading-skeleton ng-if="$ctrl.busy"></loading-skeleton>
        <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
        <div class="diag-stack" ng-if="$ctrl.view && !$ctrl.busy">
            <p ng-if="$ctrl.view.status!=='ready'" role="status" class="inline-alert inline-alert--warning">{{$ctrl.status[$ctrl.view.status]}}</p>
            <div class="diag-outcomes" ng-if="$ctrl.view.capture">
                <span>响应 <b>{{$ctrl.view.responded}} / {{$ctrl.view.proxies}} 台</b></span><span>窗口 <b>{{$ctrl.view.seconds|number:1}} 秒</b></span>
                <span>未归属流量 <b>{{$ctrl.size($ctrl.view.unassigned_bps)}} / 秒</b></span>
            </div>
            <div class="diag-stack" ng-if="$ctrl.plan">
                <div class="diag-outcomes"><span>建议迁槽 <b>{{$ctrl.plan.moves.length}}</b></span>
                    <span>最高目标负载比 <b>{{$ctrl.plan.before_peak|number:2}} → {{$ctrl.plan.after_peak|number:2}}</b></span>
                    <span>加权偏差 <b>{{$ctrl.plan.before_score|number:4}} → {{$ctrl.plan.after_score|number:4}}</b></span>
                </div>
                <p class="inline-alert inline-alert--warning" ng-if="$ctrl.plan.dominant_slot!=null">
                    Slot {{$ctrl.plan.dominant_slot}} 的负载超过最大单组目标。迁槽无法拆开一个热点，请评估缓存或业务拆分。
                    <span ng-if="$ctrl.view.hot_key_slot!=null">抽样显示单键可能占该槽一半以上负载。</span>
                </p>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="预计负载变动">
                        <thead><tr><th>Group</th><th>权重</th><th>目标值</th><th>槽数</th><th ng-if="$ctrl.traffic()">键访问 / 秒</th><th ng-if="$ctrl.traffic()">可归属流量 / 秒</th></tr></thead>
                        <tbody><tr ng-repeat="g in $ctrl.plan.groups">
                            <td>{{g.id}}</td><td>{{g.weight}}</td><td>{{$ctrl.target(g.target)}}</td>
                            <td>{{g.before.slots}} → {{g.after.slots}}</td>
                            <td ng-if="$ctrl.traffic()">{{g.before.qps|number:1}} → {{g.after.qps|number:1}}</td>
                            <td ng-if="$ctrl.traffic()">{{$ctrl.size(g.before.bytes_per_second)}} → {{$ctrl.size(g.after.bytes_per_second)}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <p ng-if="!$ctrl.plan.moves.length">在当前约束下没有进一步降低偏差的单槽移动。</p>
                <div class="diag-scroll" ng-if="$ctrl.plan.moves.length">
                    <table class="diag-table" aria-label="建议迁移明细">
                        <thead><tr><th>顺序</th><th>Slot</th><th>来源 → 目标</th><th ng-if="$ctrl.traffic()">键访问 / 秒</th><th ng-if="$ctrl.traffic()">可归属流量 / 秒</th></tr></thead>
                        <tbody><tr ng-repeat="m in $ctrl.plan.moves">
                            <td>{{$index+1}}</td><td>{{m.slot}}</td><td>{{m.from}} → {{m.to}}</td>
                            <td ng-if="$ctrl.traffic()">{{m.qps|number:1}}</td><td ng-if="$ctrl.traffic()">{{$ctrl.size(m.bytes_per_second)}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <p class="form-hint">本次为模拟结果。窗口流量无法反映槽内存，执行迁移前需要可靠的容量数据。</p>
            </div>
        </div>
    </section>`,
    controller:['Api','Format',function(Api,Format){
        const c=this;
        let epoch=0;
        c.size=n=>Format.bytes(Math.round(n));
        c.traffic=()=>c.plan?.mode!=='weighted';
        c.target=n=>c.plan.mode==='bandwidth'?c.size(n):n.toFixed(2);
        c.status={incomplete:'缺少完整流量样本。请到在线诊断开启全部 Proxy 的同批流量采集，并核对采样覆盖与拓扑。',warming:'采集窗口不足 10 秒，稍后重新计算。',empty:'该窗口没有相应负载。',topology:'请核对全部槽已分配、至少两个有效 Group、成员同步及维护状态。'};
        c.clear=()=>{epoch++;c.view=c.plan=null;c.busy=false;c.error='';};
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
        c.$onChanges=()=>{c.clear();c.q={mode:'qps',limit:8,weights:''};};
        c.$onDestroy=()=>{epoch++;};
    }]
});

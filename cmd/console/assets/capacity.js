'use strict';

consoleApp.component('capacityPanel',{
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack" aria-label="容量分析">
        <header class="card-header">
            <div><h2 class="card-title">容量趋势与扩缩容评估</h2>
                <p>按主库计算。模拟移除 Group 后，数据量保持不变，剩余节点承担全部数据。这里只做估算，不会执行迁移。</p>
            </div>
        </header>
        <form name="options" class="diag-controls" ng-submit="options.$valid && $ctrl.load()">
            <label class="form-label">历史窗口<select class="form-control" ng-model="$ctrl.q.range" aria-label="历史窗口">
                <option value="1h">近 1 小时</option><option value="6h">近 6 小时</option><option value="1d">近 1 天</option>
                <option value="7d">近 7 天</option><option value="30d">近 30 天</option>
            </select></label>
            <label class="form-label">预测天数<input type="number" class="form-control" required min="1" max="90" ng-model="$ctrl.q.days"></label>
            <label class="form-label">目标利用率 (%)<input type="number" class="form-control" required min="10" max="95" ng-model="$ctrl.q.target"></label>
            <label class="form-label">模拟移除<select class="form-control" aria-label="模拟移除" ng-model="$ctrl.q.remove">
                <option value="0">保留全部</option><option ng-repeat="g in $ctrl.groups" value="{{g.id}}">Group {{g.id}}</option>
            </select></label>
            <button type="submit" class="button button-primary" ng-disabled="options.$invalid || $ctrl.busy">重新评估</button>
        </form>
        <loading-skeleton ng-if="$ctrl.busy"></loading-skeleton>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <div class="diag-stack" ng-if="$ctrl.view && !$ctrl.busy">
            <div role="status" class="inline-alert" ng-class="$ctrl.view.risk==='within'?'inline-alert--info':'inline-alert--warning'">
                {{$ctrl.view.remove?'移除 Group '+$ctrl.view.remove+' 后':'当前拓扑'}} · 目标 {{$ctrl.view.target_percent}}% · {{$ctrl.risks[$ctrl.view.risk]}}
            </div>
            <div class="diag-outcomes">
                <span>主库覆盖 <b>{{$ctrl.view.complete}} / {{$ctrl.view.groups.length}}</b></span>
                <span>当前需增加 <b>{{$ctrl.size($ctrl.view.current_gap_bytes)}}</b></span>
                <span>{{$ctrl.view.days}} 天后预计需增加 <b>{{$ctrl.size($ctrl.view.forecast_gap_bytes)}}</b></span>
                <span>保留容量 <b>{{$ctrl.size($ctrl.view.remaining_bytes)}}</b></span>
                <span>利用率峰均比 <b>{{$ctrl.ratio($ctrl.view.memory_peak_ratio)}}</b></span>
                <span>QPS 峰均比 <b>{{$ctrl.ratio($ctrl.view.qps_peak_ratio)}}</b></span>
            </div>
            <p class="form-hint">按理想均匀分配计算容量下限。未计入复制开销、迁移临时空间、单键大小和实例规格。预测覆盖 {{$ctrl.view.predicted}} 个 Group，缺测时不估算整体缺口。</p>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="Group 容量排行">
                    <thead><tr><th>Group / slot</th><th>已用 / 上限</th><th>利用率</th><th>QPS</th><th>日增量</th><th>预计耗尽</th><th>趋势 / 拟合度</th><th>采样范围</th></tr></thead>
                    <tbody><tr ng-repeat="g in $ctrl.view.groups">
                        <td><button class="button button-secondary" ng-click="$ctrl.select(g)">Group {{g.id}}</button> · {{g.slots}}</td>
                        <td>{{$ctrl.size(g.used_bytes)}} / {{$ctrl.size(g.capacity_bytes)}}</td>
                        <td>{{g.percent==null?'—':(g.percent|number:1)+'%'}}</td>
                        <td>{{g.qps==null?'—':(g.qps|number:1)}}</td>
                        <td>{{$ctrl.size(g.growth_per_day)}}</td><td>{{g.days_to_full==null?'—':(g.days_to_full|number:1)+' 天'}}</td>
                        <td>{{$ctrl.labels[g.status==='ready'?g.trend:g.status]}} {{g.fit==null?'':' · R² '+(g.fit|number:2)}}</td>
                        <td>{{g.points.length||0}} 个点 · {{$ctrl.span(g)}}<div ng-if="g.boundary">截断原因 · {{$ctrl.labels[g.boundary]}}</div></td>
                    </tr></tbody>
                </table>
            </div>
            <p class="form-hint">点击 Group 查看已用内存曲线。连续 6 个样本、跨度至少 30 分钟且 R² ≥ 0.6 时给出预测。下降趋势按零增长预算。— 表示缺少数据或没有可推算的耗尽时间。</p>
            <h3 ng-if="$ctrl.lines.length" aria-live="polite">{{$ctrl.lines[0].name}}</h3>
            <trend-chart ng-if="$ctrl.lines.length" series="$ctrl.lines" height="210"></trend-chart>
            <h3>高流量 slot · 按计入各 slot 的每秒字节数排序</h3>
            <p ng-if="$ctrl.view.traffic!=='ready'">流量样本{{$ctrl.labels[$ctrl.view.traffic]}}。请核对历史或告警采集，以及各 Proxy 流量诊断批次。</p>
            <div class="diag-scroll" ng-if="$ctrl.view.traffic==='ready'">
                <table class="diag-table" aria-label="高流量 slot">
                    <thead><tr><th>slot</th><th>Group</th><th>键访问 / 秒</th><th>流量 / 秒</th></tr></thead>
                    <tbody><tr ng-repeat="s in $ctrl.view.hot"><td>{{s.slot}}</td><td>{{s.group}}</td><td>{{s.key_qps | number:1}}</td><td>{{$ctrl.size(s.bytes_per_second)}}</td></tr></tbody>
                </table>
            </div>
        </div>
    </section>`,
    controller:['Api','Format',function(Api,Format){
        const c=this;
        let version=0;
        c.labels={missing:'缺失',gap:'采样间断',generation:'主库进程变化或无法确认',stale:'已过期',limit:'容量上限变化',evicted:'发生淘汰',
            topology:'拓扑变化',role:'角色异常',unlimited:'上限未知',partial:'覆盖不完整',insufficient:'样本不足',volatile:'波动大',growing:'增长',
            declining:'下降',stable:'稳定',disabled:'历史未开启',starting:'等待采集',read_error:'读取失败',storage_error:'存储异常'};
        c.risks={unknown:'容量不完整，无法计算',exhausted:'剩余总容量不足',shortfall:'当前占用已超目标',topology:'拓扑变更中，暂缓评估',
            history:'历史数据不足以预测',future:'预计超出目标，需扩容',skew:'存在单组容量压力',within:'估算总量在目标内，仍需核对分片分布'};
        c.size=n=>n==null?'—':(n<0?'−':'')+Format.bytes(Math.round(Math.abs(n)));
        c.span=g=>g.points?.length>1?Math.floor((g.points.at(-1)[0]-g.points[0][0])/60)+' 分钟':'—';
        c.ratio=n=>n==null?'—':n.toFixed(2)+'×';
        c.select=g=>{c.lines=g?.points?.length?[{name:'Group '+g.id+' 已用 MiB',data:g.points.map(p=>[p[0]*1000,p[1]/1048576])}]:[];};
        c.load=()=>{
            const id=++version;
            c.busy=true;c.error='';
            return Api.request('GET',c.product,'/api/topom/monitor/capacity/{xauth}?'+new URLSearchParams(c.q)).then(v=>{
                if(id!==version)return;
                c.view=v;
                c.groups=v.groups;
                c.select(c.groups.find(g=>g.points?.length));
            }).catch(e=>{if(id===version){c.error=Api.errorMessage(e);c.view=null;}})
                .finally(()=>{if(id===version)c.busy=false;});
        };
        c.$onChanges=()=>{c.q={range:'1d',target:75,days:7,remove:'0'};c.view=null;c.groups=[];c.load();};
        c.$onDestroy=()=>{version++;};
    }]
});

'use strict';

dashboard.component('monitorStatus', {
    bindings: {product:'<'},
    template: `
      <div class="diag-stack" aria-label="监控链路">
        <section class="card diag-stack">
          <header class="card-header">
            <div><h2 class="card-title">监控链路</h2>
              <p>最近一次诊断 {{$ctrl.time($ctrl.v.at)}} · 本页只读取已有样本，不主动探测业务或发送通知。</p></div>
            <button type="button" class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy">刷新链路</button>
          </header>
          <loading-skeleton ng-if="$ctrl.busy&&!$ctrl.v"></loading-skeleton>
          <p role="alert" ng-if="$ctrl.error" class="inline-alert inline-alert--error">{{$ctrl.error}} <span ng-if="$ctrl.v">刷新失败，保留上次结果。请核对采样时刻。</span></p>
          <div class="coverage-grid" ng-if="$ctrl.v">
            <div ng-repeat="x in $ctrl.rows" ng-class="{'needs-check': x.check}">
              <span>{{x.title}}</span><strong>{{x.count}} / {{x.total}}</strong>
              <span>{{!x.total ? '没有登记对象' : x.check ? '覆盖不完整' : '已覆盖'}}</span>
            </div>
          </div>
          <p ng-if="$ctrl.v" class="form-hint">节点有效样本按最近 {{$ctrl.v.coverage.fresh_seconds}} 秒统计。采集成功仍需核对角色、路由和真实业务读写。</p>
          <p ng-if="$ctrl.v && !$ctrl.m" class="inline-alert inline-alert--warning">当前版本未返回链路详情，请检查 Dashboard 版本。</p>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.m">
          <h2 class="card-title">采集与历史</h2>
          <div class="diag-outcomes">
            <span>扩展帧 <b>{{$ctrl.state[$ctrl.v.coverage.snapshot_state] || '未知'}}</b></span>
            <span>帧时间 <b>{{$ctrl.time($ctrl.v.coverage.snapshot_at)}}</b></span>
            <span>采集周期 <b>{{$ctrl.m.period_seconds ? $ctrl.m.period_seconds+' 秒' : '未启用'}}</b></span>
            <span>历史落盘 <b>{{$ctrl.m.history ? ($ctrl.m.storage_error ? '异常' : '已启用') : '未启用'}}</b></span>
          </div>
          <p ng-if="$ctrl.m.metrics.monitor_coverage != null">扩展统计覆盖 {{$ctrl.m.metrics.monitor_coverage}} / {{$ctrl.v.coverage.proxies}} 台 Proxy</p>
          <p class="form-hint">只开启 OTLP 不提供本地帧。对照健康诊断报告检查缺测对象和可能原因。</p>
          <button class="text-button" type="button" ng-click="$ctrl.go('diagnostics','report')">查看健康诊断报告</button>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.m">
          <h2 class="card-title">Dashboard 信号出口</h2>
          <p class="form-hint">统计本进程启动以来的导出。收到 Collector 确认后仍需到存储端回读，未启用的信号不列出。</p>
          <div ng-if="$ctrl.signals.length" class="diag-scroll"><table class="diag-table" aria-label="OTLP 导出状态">
            <thead><tr><th>信号</th><th>尝试 / 失败批次</th><th>最近成功</th><th>最近失败</th><th>排队 / 丢弃</th></tr></thead>
            <tbody><tr ng-repeat="x in $ctrl.signals"><td>{{x.name}}</td><td>{{x.attempts}} / {{x.failures}}</td>
              <td>{{$ctrl.time(x.last_success)}}</td><td>{{$ctrl.time(x.last_failure)}}</td>
              <td>{{x.name==='metrics' ? '直接发送' : x.queued+' / '+x.dropped}}</td></tr></tbody>
          </table></div>
          <p ng-if="!$ctrl.signals.length">未启用 OTLP 出口。</p>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.m">
          <h2 class="card-title">告警评估与最近外发</h2>
          <p>引擎 {{$ctrl.state[$ctrl.a.status] || '未知'}} · 最近评估 {{$ctrl.time($ctrl.a.evaluated_at)}}</p>
          <div ng-if="$ctrl.a.status==='ready'||$ctrl.a.status==='storage_error'" class="diag-outcomes">
            <span>启用规则 <b>{{$ctrl.a.enabled_rules}}</b></span>
            <span>已选渠道 <b>{{$ctrl.a.with_channels}} 条</b></span>
            <span>未恢复 <b>{{$ctrl.a.firing}}</b></span>
            <span>缺测 <b>{{$ctrl.a.missing}}</b></span>
            <span>累计丢弃 <b>{{$ctrl.a.dropped}}</b></span>
          </div>
          <p>最近外发记录 {{$ctrl.time($ctrl.a.record_at)}} · {{$ctrl.state[$ctrl.a.delivery] || '暂无记录'}}</p>
          <p class="form-hint">外发时间为告警登记时间。渠道应答成功后，仍需向接收人确认。Dashboard 停机请依赖外部监控。</p>
          <button type="button" class="text-button" ng-click="$ctrl.go('overview','alerts')">查看规则与通知历史</button>
        </section>
      </div>`,
    controller: ['Api','Router','$scope',function (Api, Router, scope) {
        const c = this;
        let epoch = 0;
        c.time = t => t ? new Date(t*1000).toLocaleString() : '—';
        c.state = {disabled:'未启用', missing:'尚无帧', changed:'拓扑已变化', stale:'过期', ready:'可用',
            unavailable:'不可用', storage_error:'存储异常', sent:'渠道已确认', queued:'等待发送',
            failed:'失败', partial:'部分失败', dropped:'已丢弃', unknown:'结果未知'};
        c.go = (page,tab) => Router.go(c.product,page,tab);
        c.load = () => {
            const seq = ++epoch;
            c.error = null;
            c.busy = true;
            return Api.request('GET', c.product, '/api/topom/diagnostics/report/{xauth}').then(v => {
                if (epoch !== seq) return;
                const h = v?.coverage;
                const required = ['proxies','proxy_samples','servers','server_samples','groups','primary_samples','assigned','fresh_seconds'];
                if (!Number.isSafeInteger(v?.at) || v.at <= 0 || !h ||
                    required.some(k=>!Number.isSafeInteger(h[k]) || h[k]<0)) {
                    c.error = '未取得有效的采样时间或覆盖数据，请核对 Dashboard 版本与响应。';
                    return;
                }
                c.v = v;
                c.rows = [['Proxy 样本', h.proxy_samples, h.proxies], ['Server 样本', h.server_samples, h.servers],
                    ['主库样本',h.primary_samples,h.groups], ['有效 slot',h.assigned,1024]]
                    .map(([title,count,total])=>({title,count,total,check:!total || count!==total}));
                c.m = v.monitor;
                c.a = c.m?.alerts;
                c.signals = Object.entries(c.m?.signals || {}).map(([name,x])=>({name,...x}));
            }).catch(e=>{if (epoch===seq) c.error=Api.errorMessage(e);})
              .finally(()=>{if (epoch===seq) c.busy=false;});
        };
        c.$onChanges = ()=>{
            c.v=c.m=c.a=null;
            c.load();
        };
        c.$onDestroy = () => { epoch++; };
        // 与总览共用刷新节奏，避免另设后台定时器或并发重复请求。
        scope.$on('monitor:refresh',()=>{if (!c.busy)c.load();});
    }]
});

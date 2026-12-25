'use strict';

consoleApp.component('engineCapabilities', {
    bindings: {product:'<'},
    template: `
    <section class="card diag-stack slots-panel" aria-label="内核兼容性">
        <header class="card-header">
            <div>
                <h2 class="card-title">内核兼容性</h2>
                <p>按当前拓扑查询 Valkey 版本、命令和参数。仅报告差异，不修改节点。</p>
            </div>
            <button type="button" class="button button-secondary" ng-click="$ctrl.toggle()"
                ng-attr-aria-expanded="{{$ctrl.open}}">{{$ctrl.open ? '收起巡检' : '检查内核差异'}}</button>
        </header>
        <div ng-if="$ctrl.open" class="diag-stack">
            <form class="diag-controls" name="query" ng-submit="query.$valid && $ctrl.inspect(0)">
                <label class="form-label">Group ID
                    <input class="form-control" type="number" step="1" min="1" max="9999" ng-model="$ctrl.group"
                        placeholder="留空检查全部" ng-disabled="$ctrl.busy" ng-change="$ctrl.reset()">
                </label>
                <button type="submit" class="button button-primary" ng-disabled="$ctrl.busy || query.$invalid">开始检查</button>
                <span class="form-hint">每页最多 32 个节点。差异对照本次范围内首个持有 Server 的组的拓扑中的主库。</span>
            </form>
            <p role="status" ng-if="$ctrl.busy">正在核对已登记节点…</p>
            <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
            <div class="diag-stack" ng-if="$ctrl.view">
                <div class="diag-outcomes">
                    <strong>{{$ctrl.view.strict ? '严格准入已启用' : '基础准入'}}</strong>
                    <span>严格基线 Valkey {{$ctrl.view.version}} · {{$ctrl.view.expected}} 条命令及子命令 · {{$ctrl.view.databases}} 个 DB</span>
                    <span ng-if="$ctrl.view.reference">对照主库 {{$ctrl.view.reference}} · {{$ctrl.label($ctrl.view.reference_status)}}</span>
                </div>
                <p class="form-hint">不兼容表示未满足严格基线。参数取值和命令描述与对照主库不同仅作提示。对照主库不可用时无法比较差异。</p>
                <div class="data-table-scroll" ng-if="$ctrl.view.nodes.length">
                    <table class="result-table">
                        <thead><tr><th>Group / Server</th><th>版本 / DB 数</th><th>命令及子命令</th><th>检查结果</th><th>差异明细</th></tr></thead>
                        <tbody>
                            <tr ng-repeat="row in $ctrl.view.nodes track by row.address">
                                <td>G{{row.group}} · {{row.index ? '副本' : '主库'}}<br>{{row.address}}</td>
                                <td>{{row.version || '未知'}} / {{row.databases || '—'}}</td>
                                <td>{{row.status === 'unavailable' ? '—' : row.commands + ' / ' + $ctrl.view.expected}}
                                    <br ng-if="row.additional"><small ng-if="row.additional">清单外 {{row.additional}} 条</small></td>
                                <td>{{$ctrl.label(row.status)}}</td>
                                <td>
                                    <div ng-repeat="d in row.details track by d.label" style="max-width:32rem;white-space:normal;overflow-wrap:anywhere">
                                        <strong>{{d.label}}</strong> {{d.names}}
                                    </div>
                                    <span ng-if="!row.details.length">{{row.status === 'unavailable' ? '请核对连接、认证及超时' : '—'}}</span>
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>
                <p ng-if="!$ctrl.view.nodes.length">暂无已登记的 Server。</p>
                <div class="card-actions">
                    <button class="button button-secondary" type="button" ng-if="$ctrl.offset" ng-click="$ctrl.inspect($ctrl.offset - 32)">上一页</button>
                    <button class="button button-secondary" type="button" ng-if="$ctrl.view.next" ng-click="$ctrl.inspect($ctrl.view.next)">下一页</button>
                </div>
            </div>
        </div>
    </section>`,
    controller:['Api', function(Api){
        const c=this;
        let epoch=0;
        const labels={ready:'符合基线',different:'存在差异',incompatible:'不兼容',unavailable:'不可用'};
        const groups={problems:'未通过',missing:'缺少命令',arity:'参数个数不同',invalid_settings:'不符合基线的参数',
            command_drift:'命令描述差异',setting_drift:'参数差异'};
        c.label=value=>labels[value] || '未检查';
        c.reset=()=>{epoch++;c.busy=false;c.view=null;c.offset=0;c.error='';};
        c.$onChanges=()=>{c.open=false;c.group=null;c.reset();};
        c.$onDestroy=()=>{epoch++;};
        c.toggle=()=>{c.open=!c.open;c.reset();};
        c.inspect=offset=>{
            if(c.busy) return;
            const previous=c.view && c.view.topology;
            const id=++epoch;
            c.view=null;
            c.busy=true;
            c.error='';
            const q=new URLSearchParams({group:c.group || 0,offset});
            if(offset && previous) q.set('topology',previous);
            return Api.request('GET',c.product,'/api/topom/group/capabilities/{xauth}?'+q).then(v=>{
                if(id!==epoch) return;
                if(offset && previous!==v.topology){c.error='拓扑已变化，请从首页重新检查。';return;}
                for(const row of v.nodes){
                    row.details=Object.entries(groups).filter(([k])=>row[k]?.length)
                        .map(([k,label])=>({label,names:row[k].join('、')}));
                }
                c.view=v;
                c.offset=offset;
            },e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
    }]
});

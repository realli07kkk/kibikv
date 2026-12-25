'use strict';

consoleApp.component('slotInspection', {
    bindings: {product: '<'},
    template: `
    <section class="card diag-stack slots-panel" aria-label="slot 归属巡检">
        <header class="card-header">
            <div>
                <h2 class="card-title">slot 归属与异步批次</h2>
                <p>按 DB 比对主库实际键数与稳定 slot 表。未分配、迁移中及维护中的 slot 单列，不自动删除或移动数据。</p>
            </div>
        </header>
        <form name="query" class="diag-controls" ng-submit="query.$valid && $ctrl.inspect()">
            <label class="form-label">数据库编号<input type="number" min="0" max="2147483647" step="1" class="form-control" ng-model="$ctrl.db" ng-disabled="$ctrl.busy" required></label>
            <label class="form-label">Group 编号<input type="number" min="1" max="9999" class="form-control" ng-model="$ctrl.group" placeholder="全部主库" ng-change="$ctrl.index=false" ng-disabled="$ctrl.busy"></label>
            <label><input type="checkbox" ng-disabled="!$ctrl.group || $ctrl.busy" ng-model="$ctrl.index"> 完整检查单组本地索引</label>
            <button class="button button-primary" type="submit" ng-disabled="query.$invalid || $ctrl.busy">{{$ctrl.busy?'执行中':'开始巡检'}}</button>
        </form>
        <p class="inline-alert inline-alert--warning" ng-if="$ctrl.index">SLOTSCHECK 全量遍历所选主库的当前 DB，可能阻塞业务。请在低峰期操作。</p>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <p role="status" ng-if="$ctrl.result">{{$ctrl.result}}</p>
        <div class="diag-stack" ng-if="$ctrl.view">
            <div class="diag-outcomes">
                <strong>DB {{$ctrl.view.db}} · {{$ctrl.view.at * 1000 | date:'MM-dd HH:mm:ss'}}</strong>
                <span>主库 {{$ctrl.view.nodes.length}}</span>
                <span>本页不属于所在分组的键 <b>{{$ctrl.misplaced | number}}</b></span>
                <span ng-if="$ctrl.view.incomplete">存在跳过或未完成的检查</span>
                <button class="button button-secondary" ng-if="$ctrl.view.next" ng-click="$ctrl.inspect(true)" ng-disabled="$ctrl.busy">下一批 Group</button>
            </div>
            <div class="diag-scroll"><table class="diag-table" aria-label="主库 slot 归属">
                <thead><tr><th>Group</th><th>主库</th><th>状态</th><th>键总数</th><th>跳过的键</th><th>不属于本分组的键</th><th>本地索引</th><th>异步迁移</th></tr></thead>
                <tbody><tr ng-repeat="n in $ctrl.view.nodes track by n.group">
                    <td>{{n.group}}</td><td>{{n.address || '—'}}</td><td>{{$ctrl.label(n.status)}}</td>
                    <td>{{n.status==='ok' ? n.keys : '—'}}</td><td>{{n.status==='ok' ? n.skipped : '—'}}</td>
                    <td>{{n.status==='ok' ? n.misplaced : '—'}}</td><td>{{$ctrl.label(n.index)}}</td><td>{{$ctrl.label(n.async_status)}}</td>
                </tr></tbody>
            </table></div>
            <div ng-repeat="n in $ctrl.view.nodes track by n.group" ng-if="n.misplaced || n.async">
                <div ng-if="n.misplaced">
                    <p class="inline-alert inline-alert--warning">Group {{n.group}} 存在不属于本分组的键。核对 slot 迁移记录和两端内容，暂停相关写入后再处理。</p>
                    <div class="diag-outcomes"><span ng-repeat="row in n.rows track by row.slot">slot {{row.slot}} · 应属 Group {{row.owner}} · {{row.keys}} 键</span></div>
                    <p ng-if="n.omitted">另有 {{n.omitted}} 个 slot 未列出</p>
                </div>
                <div class="diag-stack" ng-if="n.async">
                    <div class="diag-outcomes">
                        <strong>Group {{n.group}} → {{n.async.target}}</strong>
                        <span>待确认 {{n.async.sending}}</span><span>等待连接 {{n.async.blocked}}</span>
                        <span>空闲 {{n.async.idle_ms}} ms</span><span>超时 {{n.async.timeout_ms}} ms</span>
                        <span ng-if="n.async.batch">批次 {{n.async.batch.keys}} 键 · 已发 {{n.async.batch.emitted}} 条 · 上限 {{n.async.batch.max_bulks}} 条 / {{n.async.batch.max_bytes}} B</span>
                    </div>
                    <div class="card-actions">
                        <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.control(n,'fence')">等待批次结束</button>
                        <button class="button button-danger" ng-disabled="$ctrl.busy || !$ctrl.view.paused" ng-click="$ctrl.control(n,'cancel')">取消异步批次</button>
                        <span class="form-hint" ng-if="!$ctrl.view.paused">先停用 Action 并重新巡检，才能取消。</span>
                    </div>
                </div>
            </div>
        </div>
    </section>`,
    controller: ['Api','Confirm',function (Api,Confirm) {
        const c=this;
        let epoch=0;
        const labels={ok:'正常',unstable:'组状态不稳定',not_primary:'主库身份不符',unavailable:'不可用',denied:'权限不足',
            timeout:'超时',malformed:'格式错误',idle:'无缓存连接',cached:'空闲连接',active:'批次进行中',
            not_checked:'未检查',failed:'检查失败',unsupported:'不支持'};
        c.label=value=>labels[value] || '未知';
        c.$onChanges=()=>{
            epoch++;
            c.view=c.group=null;
            c.busy=c.index=false;
            c.db=0;
            c.result=c.error='';
        };
        c.$onDestroy=()=>{epoch++;};
        c.inspect=(next=false)=>{
            if(c.busy) return;
            const q=next ? {db:c.view.db,after:c.view.next,topology:c.view.topology} :
                {db:c.db,group:c.group||0,check_index:!!c.index};
            const id=++epoch;
            c.view=null;
            c.busy=true;
            c.error=c.result='';
            return Api.request('PUT',c.product,'/api/topom/slots/inspect/{xauth}',q).then(v=>{
                if(id!==epoch)return;
                c.view=v;
                c.misplaced=v.nodes.reduce((sum,n)=>sum+n.misplaced,0);
            }).catch(e=>{if(id===epoch)c.error=Api.errorMessage(e);}).finally(()=>{if(id===epoch)c.busy=false;});
        };
        c.control=(n,action)=>{
            if(c.busy) return;
            const cancel=action==='cancel', id=epoch;
            const body={action,group:n.group,db:c.view.db,run_id:n.run_id,topology:c.view.topology,
                target:n.async.target,last_use_ms:n.async.last_use_ms,confirm:true};
            c.busy=true;
            c.error=c.result='';
            return Confirm.open({title:cancel?'取消异步批次？':'等待当前批次结束？',
                message:cancel?'释放此 DB 的迁移连接。已确认的写入不会回滚，队列保持暂停。':'仅等待此 DB 的当前批次，不暂停后续调度。',
                details:{DB:body.db,Group:n.group,来源:n.address,目标:body.target},danger:cancel,confirmText:cancel?'确认取消批次':'确认等待'})
                .then(()=>{
                    if(id!==epoch)return;
                    c.view=null;
                    return Api.request('PUT',c.product,'/api/topom/slots/async/{xauth}',body).then(v=>{
                        if(id===epoch)c.result=({cancelled:'连接已释放，请复核两端数据。',idle:'未找到缓存连接。',fenced:'当前批次已结束，请重新巡检。'})[v.result];
                    },e=>{if(id===epoch)c.error=Api.errorMessage(e);});
                },()=>{}).finally(()=>{if(id===epoch)c.busy=false;});
        };
    }]
});

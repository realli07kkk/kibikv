'use strict';

dashboard.component('alertGuide', {
    bindings: {item:'<', product:'<'},
    template: `
        <details class="alert-guide" ng-if="$ctrl.g">
            <summary>{{$ctrl.g.title}} · 排查</summary>
            <p ng-if="$ctrl.g.condition">{{$ctrl.g.condition}} <span ng-if="$ctrl.g.unit && $ctrl.g.unit!=='1'">（单位 {{$ctrl.g.unit}}）</span></p>
            <p>{{$ctrl.g.advice}}</p>
            <div class="guide-actions">
                <a ng-if="$ctrl.g.grafana" ng-href="{{$ctrl.g.grafana}}" target="_blank" rel="noopener noreferrer">故障窗口 ↗</a>
                <button ng-if="$ctrl.g.page" type="button" class="text-button" ng-click="$ctrl.open()">查看关联页面</button>
                <a ng-if="$ctrl.g.docs" ng-href="{{$ctrl.g.docs}}" target="_blank" rel="noopener noreferrer">排障手册 ↗</a>
            </div>
        </details>`,
    controller: ['Router', function (Router) {
        this.$onChanges = () => { this.g = this.item?.guide; };
        this.open = () => {
            const [page,id] = this.g.page.split('/');
            Router.go(this.product,page,id);
        };
    }]
});

dashboard.component('alertsPanel', {
    bindings: {product:'<'},
    template: `
    <div class="diag-stack">
        <section class="card">
            <header class="card-header">
                <div><h2 class="card-title">当前告警 · {{$ctrl.active.length || 0}}</h2>
                    <p ng-if="$ctrl.view.at">采集于 {{$ctrl.date($ctrl.view.at)}} · 规则版本 #{{$ctrl.view.revision}} · 丢弃 {{$ctrl.view.dropped || 0}} 项</p>
                </div>
                <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy || $ctrl.draft">刷新告警</button>
            </header>
            <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
            <p ng-if="$ctrl.view.status==='disabled'" class="form-hint">告警未启用。请在 Dashboard 配置 alerts_enabled 和 alert_directory 后重启。</p>
            <p ng-if="$ctrl.view.status==='storage_error'" role="alert" class="inline-alert inline-alert--error">告警存储不可用。请检查 Dashboard 配置、目录权限与磁盘空间。最新处理状态可能尚未保存。</p>
            <p class="form-hint" ng-if="$ctrl.view.status==='ready' && !$ctrl.active.length">暂无触发或等待中的告警。</p>
            <div class="diag-scroll" ng-if="$ctrl.active.length">
                <table class="diag-table" aria-label="当前告警"><thead><tr><th>级别 / 规则</th><th>资源</th><th>最近观测</th><th>开始时间</th><th>状态</th><th>处理</th></tr></thead>
                    <tbody><tr ng-repeat="a in $ctrl.active track by a.id">
                        <td>{{$ctrl.level[a.severity]}} · {{a.rule_id}}<alert-guide item="a" product="$ctrl.product"></alert-guide></td><td>{{a.resource}}</td>
                        <td>{{a.metric}} = {{a.value | number:3}}</td><td>{{$ctrl.date(a.since)}}</td>
                        <td>{{a.missing ? '缺测' : !a.fired ? '持续计时' : $ctrl.delivery[a.suppressed] || '已触发'}} {{a.ack ? '· 已认领' : ''}}</td>
                        <td><button class="button button-secondary" ng-if="a.fired && !a.ack" ng-disabled="$ctrl.busy || $ctrl.draft" ng-click="$ctrl.load({op:'ack',incident_id:a.id})">认领并停止提醒</button>
                            <button class="button button-secondary" ng-if="a.missing" ng-disabled="$ctrl.busy || $ctrl.draft" ng-click="$ctrl.confirm('关闭缺测告警',{op:'close',incident_id:a.id})">关闭</button></td>
                    </tr></tbody>
                </table>
            </div>
        </section>
        <section class="card" ng-if="$ctrl.view.templates.length">
            <header class="card-header">
                <div><h2 class="card-title">规则与通知</h2><p>先选模板或编辑已有规则。渠道在 Dashboard 本地配置，留空仅记入历史。</p></div>
                <button class="button button-primary" ng-if="!$ctrl.draft" ng-disabled="$ctrl.busy" ng-click="$ctrl.edit($ctrl.view.templates[0])">新建规则</button>
            </header>
            <form name="form" ng-if="$ctrl.draft" ng-submit="form.$valid && $ctrl.save()">
                <div class="diag-controls">
                    <label ng-if="!$ctrl.existing" class="form-label">规则模板<select class="form-control" ng-model="$ctrl.template" ng-options="r as (r.id + ' · ' + (r.event || r.metric)) for r in $ctrl.view.templates" ng-change="$ctrl.edit($ctrl.template)"></select></label>
                    <label class="form-label">规则 ID<input class="form-control" required maxlength="64" ng-pattern="/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/" ng-disabled="$ctrl.existing" ng-model="$ctrl.draft.id"></label>
                    <label class="form-label">告警级别<select class="form-control" ng-model="$ctrl.draft.severity" ng-options="key as val for (key,val) in $ctrl.level"></select></label>
                    <label class="form-label">精确资源<input class="form-control" placeholder="如 group/1，留空匹配全部" maxlength="256" ng-model="$ctrl.draft.resource"></label>
                    <label class="form-label" ng-if="$ctrl.draft.event">运维事件<select class="form-control" ng-options="k for k in $ctrl.view.events" ng-model="$ctrl.draft.event"></select></label>
                </div>
                <div class="diag-controls" ng-if="!$ctrl.draft.event">
                    <label class="form-label">资源类型<select class="form-control" ng-model="$ctrl.draft.scope" ng-options="k for k in $ctrl.view.scopes"></select></label>
                    <label class="form-label">监控指标<input required class="form-control" maxlength="96" ng-pattern="/^[a-z][a-z0-9_]*$/" ng-model="$ctrl.draft.metric"></label>
                    <label class="form-label">比较方式<select class="form-control" ng-model="$ctrl.draft.op" ng-options="k as v for (k,v) in $ctrl.ops"></select></label>
                    <label class="form-label">阈值<input class="form-control" type="number" step="any" required ng-model="$ctrl.draft.threshold"></label>
                    <label class="form-label">持续秒数<input class="form-control" type="number" min="0" max="86400" required ng-model="$ctrl.draft.for_seconds"></label>
                    <label class="form-label">重复间隔（0 仅一次）<input class="form-control" type="number" min="0" max="86400" required ng-model="$ctrl.draft.repeat_seconds"></label>
                </div>
                <div class="diag-controls">
                    <label class="form-label">被触发中的规则抑制<select class="form-control" ng-model="$ctrl.draft.inhibit_by" ng-options="r.id as r.id for r in $ctrl.parents"><option value="">无</option></select></label>
                    <label ng-repeat="name in $ctrl.view.channels"><input type="checkbox" ng-model="$ctrl.checked[name]"> {{name}}</label>
                    <label><input type="checkbox" ng-model="$ctrl.draft.disabled"> 暂停规则</label>
                    <button class="button button-primary" ng-disabled="form.$invalid || $ctrl.busy">保存规则</button>
                    <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.draft=null">取消</button>
                </div>
                <p class="form-hint">使用历史监控中的指标名。缺测不按零值处理。重复间隔为 0 或 60 至 86400 秒。编辑后此规则重新计时。</p>
            </form>
            <div class="diag-scroll" ng-if="!$ctrl.draft && $ctrl.rules.length">
                <table class="diag-table" aria-label="告警规则"><thead><tr><th>规则</th><th>匹配条件</th><th>渠道</th><th>状态</th><th>操作</th></tr></thead>
                    <tbody><tr ng-repeat="r in $ctrl.rules track by r.id">
                        <td>{{r.id}} · {{$ctrl.level[r.severity]}}</td>
                        <td>{{r.resource || r.scope}} {{r.event || r.metric + ' ' + $ctrl.ops[r.op] + ' ' + r.threshold + ' 持续 ' + r.for_seconds + ' 秒'}}<div ng-if="r.inhibit_by">受 {{r.inhibit_by}} 抑制</div></td>
                        <td>{{r.channels.join('、') || '仅本地'}}</td>
                        <td>{{r.disabled ? '已停用' : $ctrl.silent(r) ? '静默至 ' + $ctrl.date($ctrl.view.silence[r.id]) : '启用'}}</td>
                        <td><button class="button button-secondary" ng-click="$ctrl.edit(r,true)" ng-disabled="$ctrl.busy">编辑</button>
                            <button class="button button-secondary" ng-click="$ctrl.silence(r)" ng-disabled="$ctrl.busy">{{$ctrl.silent(r) ? '恢复通知' : '静默 1 小时'}}</button>
                            <button class="button button-secondary" ng-click="$ctrl.confirm('删除规则 '+r.id,{op:'delete',id:r.id})" ng-disabled="$ctrl.busy">删除</button></td>
                    </tr></tbody>
                </table>
            </div>
        </section>
        <section class="card" ng-if="$ctrl.view.history.length"><header class="card-header"><h2 class="card-title">处理与通知历史</h2>
            <input type="search" placeholder="筛选规则或资源" class="form-control" aria-label="历史筛选" ng-model="$ctrl.query"></header>
            <div class="diag-scroll"><table class="diag-table" aria-label="告警历史">
                <thead><tr><th>时间</th><th>操作</th><th>规则</th><th>资源 / 指标</th><th>投递</th></tr></thead>
                <tbody><tr ng-repeat="h in $ctrl.view.history | filter:$ctrl.query | limitTo:$ctrl.limit track by h.seq">
                    <td>{{$ctrl.date(h.at)}}</td><td>{{$ctrl.actions[h.action] || h.action}}</td><td>{{h.rule_id}}<alert-guide item="h" product="$ctrl.product"></alert-guide></td>
                    <td>{{h.resource}} {{h.metric}} {{h.metric && h.action!=='event' ? h.value : ''}}</td>
                    <td>{{$ctrl.delivery[h.delivery]}} {{h.failed.join('、')}}</td>
                </tr></tbody></table></div>
            <button ng-if="$ctrl.limit<$ctrl.view.history.length" class="button button-secondary" ng-click="$ctrl.limit=$ctrl.limit+50">显示更多</button>
        </section>
    </div>`,
    controller:['Api','Confirm',function(Api,Confirm) {
        const c = this;
        let epoch = 0;
        c.level = {warning:'警告',critical:'严重',info:'信息'};
        c.ops = {gt:'>',ge:'≥',lt:'<',le:'≤',eq:'='};
        c.delivery = {silenced:'静默',inhibited:'被抑制',local:'仅本地',sent:'已发送',partial:'部分失败',failed:'失败',queued:'等待发送',unknown:'结果未知',dropped:'已丢弃'};
        c.actions = {save:'保存规则',delete:'删除规则',silence:'静默',resume:'恢复通知',ack:'认领',close:'关闭',cancelled:'取消',archived:'缺测归档',event:'运维事件',firing:'触发',repeat:'重复提醒',resolved:'恢复'};
        c.date = at => at ? new Date(at*1000).toLocaleString() : '—';
        c.load = body => {
            const id = ++epoch;
            c.busy = true;
            c.error = '';
            if (body) body.expected_revision = c.view.revision;
            return Api.request(body ? 'PUT':'GET', c.product,'/api/topom/alerts/{xauth}',body).then(v=>{
                if (epoch!==id) return;
                c.view = v;
                c.draft = null;
                c.active = Object.values(v.active || {}).sort((a,b)=>b.since-a.since);
                c.rules = Object.values(v.rules || {});
                c.now = Math.floor(Date.now()/1000);
            }).catch(e=>{ if (epoch===id) c.error=Api.errorMessage(e); })
                .finally(()=>{ if (epoch===id) c.busy=false; });
        };
        c.$onChanges = () => {
            c.view = c.draft = c.active = null;
            c.query = '';
            c.limit = 50;
            c.load();
        };
        c.$onDestroy = () => { epoch++; };
        c.edit = (r,existing) => {
            c.template = r;
            c.existing = !!existing;
            c.draft = angular.copy(r);
            if (!existing && c.view.rules[r.id]) c.draft.id = '';
            c.checked = Object.create(null);
            (r.channels || []).forEach(x=>{ c.checked[x]=true; });
            c.parents = c.rules.filter(x=>!x.event && (!existing || x.id!==r.id));
        };
        c.confirm = (title,body) => {
            const id=epoch;
            c.busy=true;
            return Confirm.open({title,details:body,message:'变更将立即生效。请核对规则与目标。',danger:true,confirmText:'确认变更'})
                .then(()=>{ if (id===epoch) return c.load(body); },()=>{ if (id===epoch) c.busy=false; });
        };
        c.save = () => {
            const r = angular.copy(c.draft);
            if (!c.existing && Object.hasOwn(c.view.rules,r.id)) { c.error='规则 ID 已存在。'; return; }
            if (!r.inhibit_by) delete r.inhibit_by;
            if (!r.event && r.repeat_seconds>0 && r.repeat_seconds<60) { c.error='重复间隔最少 60 秒。'; return; }
            r.channels=(c.view.channels || []).filter(x=>c.checked[x]);
            return c.confirm('保存告警规则 '+r.id,{op:'save',rule:r});
        };
        c.silent = r => c.view.silence[r.id]>c.now;
        c.silence = r => c.load({op:'silence',id:r.id,until:c.silent(r) ? 0 : Math.floor(Date.now()/1000)+3600});
    }]
});

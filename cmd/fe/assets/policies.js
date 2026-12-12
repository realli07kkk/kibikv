'use strict';

dashboard.constant('PolicySchemas', {
    'connection-limit': {
        title: 'IP 连接保护',
        hint: '每个 Proxy 按 TCP 对端 IP 独立计数，同一 NAT 后的客户端共享额度。已有连接计入上限，调低后只限制新连接。条件为空时对每个 IP 分别生效。',
        fields: [['source', '来源 IP / CIDR', 'text'], ['max_online', '单 IP 连接上限'], ['new_per_second', '每秒新建连接'], ['burst', '突发连接数']],
        validate: r => !r.max_online && !r.new_per_second ? '请填写连接上限或建连速率。' :
            r.burst && !r.new_per_second ? '请为突发额度设置建连速率。' : ''
    },
    'rate-limit': {
        title: '多维限流',
        hint: '额度按每个 Proxy 独立计算。按优先级从高到低，观察和执行各取首条命中规则。同级按列表顺序。输出采用软上限，单次最多延迟 250 毫秒。',
        filter: true,
        fields: [
            ['qps', '每秒请求数'], ['burst', '突发请求数'], ['max_request', '单请求字节上限'],
            ['input_bps', '输入字节 / 秒'], ['output_bps', '输出字节 / 秒']
        ],
        validate: r => !r.qps && !r.max_request && !r.input_bps && !r.output_bps ? '请至少填写一个上限。' :
            r.burst && !r.qps ? '请为突发额度设置每秒请求数。' : ''
    }
});

dashboard.component('policyCenter', {
    bindings: {product: '<'},
    template: `
        <div class="diag-stack policy-center" aria-label="治理策略">
            <section class="card">
                <header class="card-header">
                    <div><h2 class="card-title">{{$ctrl.schema.title}} <span ng-if="$ctrl.view">· 版本 #{{$ctrl.view.revision}}</span></h2>
                        <p>{{$ctrl.schema.hint}}</p></div>
                    <div class="card-actions">
                        <select ng-if="$ctrl.kinds.length>1" class="form-control" aria-label="策略类型" ng-model="$ctrl.kind"
                            ng-change="$ctrl.change()" ng-disabled="$ctrl.busy || $ctrl.draft"
                            ng-options="k as $ctrl.schemas[k].title for k in $ctrl.kinds"></select>
                        <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy || $ctrl.draft">刷新策略</button>
                        <button class="button button-primary" ng-click="$ctrl.edit()" ng-disabled="$ctrl.busy || !$ctrl.view || $ctrl.draft">新增规则</button>
                    </div>
                </header>
                <p ng-if="$ctrl.error" role="alert" class="inline-alert inline-alert--error">{{$ctrl.error}}</p>
                <form class="diag-stack" name="editor" ng-if="$ctrl.draft" ng-submit="editor.$valid && $ctrl.save()">
                    <div class="diag-controls">
                        <label class="form-label">规则 ID<input class="form-control" ng-model="$ctrl.draft.id" required pattern="[A-Za-z0-9_.:\\-]{1,96}" ng-disabled="$ctrl.editing"></label>
                        <label class="form-label">优先级<input class="form-control" type="number" min="0" max="1000000" ng-model="$ctrl.draft.priority"></label>
                        <label class="form-label">运行模式<select class="form-control" ng-model="$ctrl.draft.mode">
                            <option value="observe">仅观察</option><option value="enforce">执行</option></select></label>
                        <label class="form-label">生效时间（本地）<input class="form-control" type="datetime-local" step="1" ng-model="$ctrl.start"></label>
                        <label class="form-label">失效时间（可选）<input class="form-control" type="datetime-local" step="1" ng-model="$ctrl.end"></label>
                        <button type="button" class="button button-secondary" ng-click="$ctrl.temporary()">限时 30 分钟</button>
                    </div>
                    <div class="diag-controls">
                        <label class="form-label">下发范围<select class="form-control" ng-model="$ctrl.scope">
                            <option value="all">全部 Proxy（含新增）</option><option value="selected">指定节点灰度</option>
                        </select></label>
                        <label ng-if="$ctrl.scope==='selected'" ng-repeat="p in $ctrl.view.proxies">
                            <input type="checkbox" ng-model="$ctrl.targets[p.token]"> {{p.address}}</label>
                    </div>
                    <div class="diag-controls" ng-if="$ctrl.schema.filter">
                        <label class="form-label">来源 IP / CIDR<input class="form-control" ng-model="$ctrl.draft.match.source" placeholder="192.0.2.0/24"></label>
                        <label class="form-label">账号<input class="form-control" ng-model="$ctrl.draft.match.user"></label>
                        <label class="form-label">DB<input class="form-control" type="number" min="0" ng-model="$ctrl.draft.match.db"></label>
                        <label class="form-label">命令<input class="form-control" ng-model="$ctrl.draft.match.command" placeholder="GET"></label>
                        <label class="form-label">读写类型<select class="form-control" ng-model="$ctrl.draft.match.access">
                            <option value="">不限</option><option value="read">读</option><option value="write">写</option>
                        </select></label>
                        <label class="form-label">Key 匹配<select class="form-control" ng-model="$ctrl.draft.match.key_type">
                            <option value="exact">精确</option><option value="prefix">前缀</option><option value="glob">单个 * 通配</option>
                        </select></label>
                        <label class="form-label">Key<input class="form-control" ng-model="$ctrl.draft.match.key" ng-trim="false"></label>
                        <label><input type="checkbox" ng-model="$ctrl.draft.match.key_base64"> Base64</label>
                        <label class="form-label">Slot<input class="form-control" type="number" min="0" max="1023" ng-model="$ctrl.draft.match.slot"></label>
                        <label class="form-label">Group<input class="form-control" type="number" min="1" max="9999" ng-model="$ctrl.draft.match.group"></label>
                    </div>
                    <div class="diag-controls">
                        <label class="form-label" ng-repeat="field in $ctrl.schema.fields">{{field[1]}}
                            <input ng-if="!field[2]" class="form-control" type="number" min="0" ng-model="$ctrl.draft[field[0]]">
                            <input ng-if="field[2]==='text'" class="form-control" ng-model="$ctrl.draft[field[0]]">
                            <select ng-if="field[2] && field[2]!=='text'" class="form-control" ng-model="$ctrl.draft[field[0]]"
                                ng-options="v[0] as v[1] for v in field[2]"></select>
                        </label>
                    </div>
                    <div class="diag-controls">
                        <button class="button button-primary" type="submit" ng-disabled="editor.$invalid || $ctrl.busy">预览变更</button>
                        <button class="button button-secondary" type="button" ng-click="$ctrl.draft=null" ng-disabled="$ctrl.busy">取消编辑</button>
                        <span class="form-hint">空条件匹配全部。时间留空时立即生效、长期有效。</span>
                    </div>
                </form>
                <p class="form-hint" ng-if="$ctrl.view && !$ctrl.view.rules.length && !$ctrl.draft">尚无规则。建议先选单节点观察，确认命中范围后再执行。</p>
                <div class="diag-scroll" ng-if="$ctrl.view.rules.length && !$ctrl.draft">
                    <table class="diag-table" aria-label="当前策略"><thead><tr><th>规则 / 优先级</th><th>模式</th><th>范围</th><th>条件与额度</th><th>有效期</th><th>操作</th></tr></thead>
                        <tbody><tr ng-repeat="r in $ctrl.view.rules track by r.id">
                            <td>{{r.id}} · {{r.priority || 0}}</td><td>{{r.disabled ? '已停用' : r.mode==='enforce' ? '执行' : '仅观察'}}</td>
                            <td>{{r.targets.length ? r.targets.length + ' 个节点' : '全部节点'}}</td>
                            <td><details><summary>{{$ctrl.describe(r)}}</summary><pre>{{r | json}}</pre></details></td>
                            <td>{{$ctrl.date(r.starts_at) || '立即'}} 至 {{$ctrl.date(r.expires_at) || '长期'}}</td>
                            <td><button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.edit(r)">编辑</button>
                                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.toggle(r)">{{r.disabled ? '启用' : '停用'}}</button>
                                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.remove(r)">删除</button></td>
                        </tr></tbody>
                    </table>
                </div>
            </section>
            <section class="card" ng-if="$ctrl.view">
                <header class="card-header"><div><h2 class="card-title">节点回执与计数</h2>
                    <p>已同步 {{$ctrl.ready}} / {{$ctrl.view.proxies.length}} 个节点。命中与拒绝按规则在当前进程内累计。</p></div>
                    <button class="button button-secondary" ng-disabled="$ctrl.busy || $ctrl.draft || !$ctrl.view.revision" ng-click="$ctrl.publish('重新同步', {retry:true})">重新同步</button>
                </header>
                <p ng-if="$ctrl.ready!==$ctrl.view.proxies.length" class="inline-alert inline-alert--warning" role="alert">目标版本已保存，部分节点未确认。请检查版本与管理端口后补发。</p>
                <div class="diag-scroll"><table class="diag-table" aria-label="策略节点回执">
                    <thead><tr><th>节点</th><th>版本</th><th>状态</th><th>规则</th><th>命中</th><th>观察超限</th><th>拒绝</th><th ng-if="$ctrl.kind==='rate-limit'">观察延迟 / 实际延迟 / 封顶</th>
                        <th ng-if="$ctrl.kind==='connection-limit'">来源记录已满</th></tr></thead>
                    <tbody ng-repeat="p in $ctrl.view.proxies track by p.token">
                        <tr ng-repeat="c in p.counters.length ? p.counters : [null]">
                            <td>{{p.address}}</td><td>{{p.revision == null ? '—' : '#' + p.revision}}</td><td>{{$ctrl.states[p.status] || '未确认'}}</td>
                            <td>{{c.id || '—'}}</td><td>{{c.matched}}</td><td>{{c.would_reject}}</td><td>{{c.rejected}}</td>
                            <td ng-if="$ctrl.kind==='rate-limit'">{{c.would_delay || 0}} / {{c.delayed || 0}} / {{c.capped || 0}}</td>
                            <td ng-if="$ctrl.kind==='connection-limit'">{{c.saturated || 0}}</td>
                        </tr>
                    </tbody>
                </table></div>
                <details class="diag-details" ng-if="$ctrl.view.history.length"><summary>版本记录与回滚</summary>
                    <div class="diag-controls" ng-repeat="h in $ctrl.view.history">
                        <span>#{{h.revision}} · {{$ctrl.date(h.updated_at) || '初始版本'}} · {{h.rules.length}} 条规则</span>
                        <button class="button button-secondary" ng-disabled="$ctrl.busy || $ctrl.draft" ng-click="$ctrl.publish('回滚到版本 #' + h.revision, {rollback:h.revision}, h.rules)">回滚到 #{{h.revision}}</button>
                    </div>
                </details>
            </section>
        </div>`,
    controller: ['Api', 'Confirm', 'PolicySchemas', function (Api, Confirm, schemas) {
        const c = this;
        let epoch = 0;
        c.schemas = schemas;
        c.kinds = Object.keys(schemas);
        c.kind = 'rate-limit';
        c.states = {ready: '已同步', behind: '版本落后', conflict: '版本冲突', unsupported: '旧版不支持'};
        c.date = v => v ? new Date(v * 1000).toLocaleString() : '';
        c.describe = r => c.schema.fields.filter(f => r[f[0]]).map(f => f[1] + ' ' + r[f[0]]).join(' · ') || '查看详情';
        c.load = body => {
            const id = ++epoch;
            c.busy = true;
            c.error = '';
            return Api.request(body ? 'PUT' : 'GET', c.product, '/api/topom/policies/{xauth}/' + c.kind, body).then(v => {
                if (id !== epoch) return;
                c.view = v;
                c.ready = v.proxies.filter(p => p.status === 'ready').length;
                c.draft = null;
            }).catch(err => { if (id === epoch) c.error = Api.errorMessage(err); })
                .finally(() => { if (id === epoch) c.busy = false; });
        };
        c.change = c.$onChanges = () => {
            c.schema = schemas[c.kind];
            c.view = c.draft = null;
            return c.load();
        };
        c.$onDestroy = () => { epoch++; };
        c.edit = r => {
            c.error = '';
            c.editing = !!r;
            c.draft = angular.copy(r || {id: '', mode: 'observe', priority: 0, ...c.schema.defaults});
            if (c.schema.filter) c.draft.match = {access: '', key_type: 'exact', ...c.draft.match};
            c.targets = Object.fromEntries((c.draft.targets || []).map(t => [t, true]));
            c.scope = c.draft.targets?.length ? 'selected' : 'all';
            c.start = r?.starts_at ? new Date(r.starts_at * 1000) : null;
            c.end = r?.expires_at ? new Date(r.expires_at * 1000) : null;
        };
        c.temporary = () => { c.end = new Date((c.start ? c.start.getTime() : Date.now()) + 1800000); c.end.setMilliseconds(0); };
        c.publish = (action, data, preview) => {
            if (c.busy) return;
            const id = epoch;
            const body = angular.copy({...data, expected_revision: c.view.revision});
            c.busy = true;
            return Confirm.open({
                title: action + '？', message: c.schema.title + ' · 当前版本 #' + c.view.revision + '。请核对适用范围与运行模式。',
                details: preview || body.rules || '向所有节点重发已保存的版本，不更新额度。',
                danger: true, confirmText: '确认发布'
            }).then(() => { if (id === epoch) return c.load(body); }, () => { if (id === epoch) c.busy = false; });
        };
        c.toggle = r => c.publish((r.disabled ? '启用 ' : '停用 ') + r.id, {rules: c.view.rules.map(x => x === r ? {...r, disabled: !r.disabled} : x)});
        c.remove = r => c.publish('删除 ' + r.id, {rules: c.view.rules.filter(x => x !== r)});
        c.save = () => {
            const clean = o => Object.fromEntries(Object.entries(o).filter(([, v]) => v != null && v !== ''));
            const r = clean(c.draft);
            if (r.match) {
                r.match = clean(r.match);
                if (!r.match.key) { delete r.match.key_type; delete r.match.key_base64; }
            }
            r.starts_at = c.start ? Math.floor(c.start.getTime() / 1000) : 0;
            r.expires_at = c.end ? Math.floor(c.end.getTime() / 1000) : 0;
            r.targets = c.scope === 'selected' ? Object.keys(c.targets).filter(k => c.targets[k]) : [];
            if (c.scope === 'selected' && !r.targets.length) { c.error = '请至少选择一个节点。'; return; }
            if (r.expires_at && r.expires_at <= r.starts_at) { c.error = '失效时间必须晚于生效时间。'; return; }
            if (!c.editing && c.view.rules.some(x => x.id === r.id)) { c.error = '规则 ID 已存在。'; return; }
            c.error = c.schema.validate(r);
            if (c.error) return;
            const rules = c.editing ? c.view.rules.map(x => x.id === r.id ? r : x) : [...c.view.rules, r];
            return c.publish('发布规则 ' + r.id, {rules}, [r]);
        };
    }]
});

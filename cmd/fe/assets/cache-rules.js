'use strict';

dashboard.component('cacheRulesPanel', {
    bindings: {product: '<', candidate: '<'},
    template: `
        <div class="diag-stack cache-rules" aria-label="限时热键缓存">
            <section class="card">
                <header class="card-header">
                    <div><h2 class="card-title">限时热键缓存</h2>
                        <p>仅缓存指定 DB 中一个字符串键的 GET 和 MGET 结果。规则到期或 Proxy 重启后自动退出。</p></div>
                    <button type="button" class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.load()">
                        <ui-icon name="refresh" size="15"></ui-icon>刷新规则
                    </button>
                </header>
                <div class="inline-alert inline-alert--info" ng-if="$ctrl.source">
                    <div>来自热点候选　DB {{$ctrl.source.db}} · slot {{$ctrl.source.slot}} · 指纹 {{$ctrl.source.id | limitTo:12}}
                        <p>请填写对应键。Dashboard 会校验本轮指纹。</p>
                    </div>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.reset()" ng-disabled="$ctrl.busy">改为手动填写</button>
                </div>
                <form name="rule" ng-submit="rule.$valid && $ctrl.add()" autocomplete="off">
                    <fieldset ng-disabled="$ctrl.busy" class="cache-rule-fields">
                        <div class="diag-controls">
                            <label class="form-label">目标 Proxy
                                <select class="form-control" required id="cache-target" ng-model="$ctrl.draft.target">
                                    <option value="">选择试用节点</option>
                                    <option ng-repeat="p in $ctrl.view.proxies" ng-value="p.token" ng-disabled="!p.revision">{{p.address}}</option>
                                    <option value="all">全部已注册代理</option>
                                </select>
                            </label>
                            <label class="form-label">DB
                                <input id="cache-db" class="form-control" type="number" required min="0" ng-readonly="$ctrl.source" ng-model="$ctrl.draft.db">
                            </label>
                            <label class="form-label">值 TTL（毫秒）
                                <input id="cache-ttl" class="form-control" type="number" required min="10" max="5000" ng-model="$ctrl.draft.ttl_ms">
                            </label>
                            <label class="form-label">规则时长（秒）
                                <input id="cache-seconds" class="form-control" type="number" required min="10" max="3600" ng-model="$ctrl.draft.seconds">
                            </label>
                        </div>
                        <div class="diag-controls">
                            <label class="form-label">键编码
                                <select class="form-control" id="cache-encoding" ng-model="$ctrl.encoding">
                                    <option value="text">UTF-8</option><option value="base64">Base64</option>
                                </select>
                            </label>
                            <label class="form-label cache-key-label">精确键名（1 至 512 字节）
                                <input id="cache-key" class="form-control" type="password" autocomplete="new-password" required spellcheck="false"
                                    ng-trim="false" ng-model="$ctrl.key" maxlength="684" placeholder="不支持通配符">
                            </label>
                        </div>
                        <div class="inline-alert inline-alert--warning">
                            <ui-icon name="alert" size="17"></ui-icon>
                            <div><strong>在值 TTL 内可能读到旧值</strong>
                                <p>直接写后端、其他代理写入、广播延迟或故障都可能留下旧值。灰度时未配置该键的节点不会广播该键的写入。</p>
                                <p ng-if="$ctrl.unavailable">部分节点未启用失效广播或未连接 Dashboard。</p>
                            </div>
                        </div>
                        <div class="cache-rule-submit">
                            <label><input id="cache-accept" type="checkbox" required ng-model="$ctrl.draft.accept_stale"> 业务允许短暂旧值，已确认目标节点和时间范围</label>
                            <button type="button" class="button button-secondary" ng-disabled="!$ctrl.key || !$ctrl.draft.target || $ctrl.draft.db == null || !$ctrl.view.revision"
                                ng-click="$ctrl.clear('clear_key',$ctrl.draft.target)">只清理此键</button>
                            <button type="submit" class="button button-primary" ng-disabled="rule.$invalid || $ctrl.busy || !$ctrl.view.revision || !$ctrl.view.proxies.length">启用限时缓存</button>
                        </div>
                    </fieldset>
                </form>
                <div ng-if="$ctrl.error" class="inline-alert inline-alert--error" role="alert">{{$ctrl.error}}</div>
                <div ng-if="$ctrl.feedback" class="inline-alert" ng-class="$ctrl.partial ? 'inline-alert--warning' : 'inline-alert--info'" role="status">{{$ctrl.feedback}}</div>
            </section>

            <section class="card" ng-if="$ctrl.view">
                <header class="card-header">
                    <div><h2 class="card-title">节点与生效范围</h2><p>只展示临时规则。每台 Proxy 共享原有缓存容量，单值最多 64 KiB。</p></div>
                </header>
                <div class="diag-scroll"><table class="diag-table" aria-label="缓存节点">
                    <thead><tr><th>Proxy</th><th>状态</th><th>生效规则</th><th>可用 DB 数</th><th>单值上限</th><th>失效广播</th></tr></thead>
                    <tbody><tr ng-repeat="p in $ctrl.view.proxies"><td>{{p.address}}</td><td>{{$ctrl.status[p.status] || p.status}}</td>
                        <td>{{p.revision ? (p.rules.length || 0) : '—'}}</td><td>{{p.databases || '—'}}</td><td>{{p.max_bytes ? $ctrl.size(p.max_bytes) : '—'}}</td>
                        <td>{{p.revision ? (p.broadcast ? '已连接' : '未连接') : '—'}}</td></tr></tbody>
                </table></div>
                <p class="form-hint" ng-if="!$ctrl.view.proxies.length">没有注册的 Proxy。</p>
            </section>
            <section class="card diag-stack" ng-if="$ctrl.view.proxies.length">
                <header class="card-header">
                    <div><h2 class="card-title">驻留与收益</h2>
                        <p>静态与临时缓存共用预算。仅把完整命中的 GET 或 MGET 计为节省一次读取，部分命中按键和字节统计。ACL 校验仍会访问后端。</p></div>
                    <button type="button" class="button button-danger" ng-click="$ctrl.clear('clear_all','all')" ng-disabled="$ctrl.busy">清理全部节点缓存</button>
                </header>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="驻留与收益">
                        <thead><tr><th>Proxy</th><th>条目 / 上限</th><th>驻留 / 预算</th><th>预算拒绝</th><th>命中键数 / 字节</th><th>预计节省读取</th><th>操作</th></tr></thead>
                        <tbody><tr ng-repeat="p in $ctrl.view.proxies track by p.token">
                            <td>{{p.address}}</td><td ng-if="!p.usage" colspan="6">暂未上报</td>
                            <td ng-if="p.usage">{{p.usage.entries}} / {{p.usage.max_entries}}</td>
                            <td ng-if="p.usage">{{$ctrl.size(p.usage.resident_bytes)}} / {{p.usage.budget_bytes ? $ctrl.size(p.usage.budget_bytes) : '未设字节上限'}}</td>
                            <td ng-if="p.usage">{{p.usage.budget_rejected}}</td>
                            <td ng-if="p.usage">{{p.usage.served_keys}} / {{$ctrl.size(p.usage.served_bytes)}}</td>
                            <td ng-if="p.usage">{{p.usage.avoided_requests}} 次</td>
                            <td ng-if="p.usage">
                                <button class="button button-secondary" ng-click="$ctrl.query(p)" ng-disabled="$ctrl.busy">查看条目</button>
                                <button class="button button-secondary" ng-click="$ctrl.clear('clear_all',p.token)" ng-disabled="$ctrl.busy">清理本节点</button>
                            </td>
                        </tr></tbody>
                    </table>
                </div>
                <div ng-if="$ctrl.node" class="diag-stack">
                    <form class="diag-controls" name="filter" ng-submit="filter.$valid && $ctrl.query($ctrl.node)">
                        <strong>{{$ctrl.node.address}}</strong>
                        <label class="form-label">条目 DB<input type="number" min="0" ng-model="$ctrl.filter.db" class="form-control"></label>
                        <label class="form-label">条目 slot 号<input type="number" min="0" max="1023" ng-model="$ctrl.filter.slot" class="form-control"></label>
                        <button class="button button-secondary" ng-disabled="$ctrl.busy || filter.$invalid">查询驻留条目</button>
                    </form>
                    <div class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.pageError">{{$ctrl.pageError}}</div>
                    <div class="diag-scroll" ng-if="$ctrl.page">
                        <p class="form-hint">采集于 {{$ctrl.page.captured_at_ms | date:'HH:mm:ss.sss'}}，仅列当时未过期的条目。过期未回收的内存仍占预算。指纹仅在本次 Proxy 进程内可比。</p>
                        <table class="diag-table" aria-label="驻留条目">
                            <thead><tr><th>指纹</th><th>规则</th><th>DB / slot</th><th>值大小</th><th>驻留计费</th><th>采集时剩余 TTL</th><th>本次填充后命中</th><th>操作</th></tr></thead>
                            <tbody><tr ng-repeat="e in $ctrl.page.entries track by e.entry_id">
                                <td title="{{e.fingerprint}}">{{e.fingerprint | limitTo:12}}</td><td>{{(e.rule_id | limitTo:8) || '静态'}}</td>
                                <td>{{e.db}} / {{e.slot}}</td><td>{{$ctrl.size(e.value_bytes)}}</td><td>{{$ctrl.size(e.resident_bytes)}}</td>
                                <td>{{e.remaining_ms}} ms</td><td>{{e.hits}}</td>
                                <td><button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.clear('clear_entry',$ctrl.node.token,e)">清理此条</button></td>
                            </tr></tbody>
                        </table>
                        <p ng-if="!$ctrl.page.entries.length">没有符合条件的驻留条目。</p>
                        <button class="button button-secondary" ng-if="$ctrl.page.next" ng-disabled="$ctrl.busy" ng-click="$ctrl.query($ctrl.node,$ctrl.page.next)">下一页条目</button>
                    </div>
                </div>
            </section>
            <section class="card" ng-if="$ctrl.batches.length">
                <header class="card-header"><div><h2 class="card-title">规则批次</h2>
                    <p>扩大范围会复用原 ID、值 TTL 与截止时间，只向缺少规则的节点补发。仅覆盖本次操作时已注册的 Proxy。</p>
                </div></header>
                <div class="diag-stack" ng-repeat="b in $ctrl.batches track by b.id">
                    <div class="diag-outcomes">
                        <code title="{{b.id}}">{{b.id | limitTo:8}}</code><span>DB {{b.db}} · slot {{b.slot}}</span>
                        <strong>已覆盖 {{b.nodes}} / {{$ctrl.view.proxies.length}} 个节点</strong>
                        <span>值 TTL {{b.ttl_ms}} ms · {{b.expires_ms | date:'MM-dd HH:mm:ss'}} 到期</span>
                        <button class="button button-secondary" ng-click="$ctrl.batch(b,'expand')"
                            ng-disabled="$ctrl.busy || b.conflict || b.diverged || b.aliases.length || b.nodes===$ctrl.view.proxies.length">扩大到全部 / 补发</button>
                        <button class="button button-secondary" ng-click="b.edit=!b.edit"
                            ng-disabled="$ctrl.busy || b.conflict || b.aliases.length">续期与调整 TTL</button>
                        <button class="button button-danger" ng-click="$ctrl.batch(b,'revoke_batch')" ng-disabled="$ctrl.busy || b.conflict">整批撤销</button>
                    </div>
                    <p class="inline-alert inline-alert--warning" ng-if="b.conflict || b.diverged || b.aliases.length">
                        {{b.conflict ? '同一 ID 对应不同键，请按节点核实并撤销。' : b.aliases.length ? '同一键有多个历史 ID，整批撤销会覆盖所有关联 ID。' : '有效期或 TTL 不一致，请先统一续期。'}}
                    </p>
                    <p class="form-hint" ng-if="b.needs_key && b.nodes!==$ctrl.view.proxies.length">扩大范围前请在上方精确键名框重新输入原键。DB 使用本批次记录。</p>
                    <form name="renew" class="diag-controls" ng-if="b.edit" ng-submit="renew.$valid && $ctrl.batch(b,'renew')">
                        <label class="form-label">新值 TTL（毫秒）<input type="number" class="form-control" min="10" max="5000" required ng-model="b.nextTTL"></label>
                        <label class="form-label">从现在起（秒）<input type="number" class="form-control" min="10" max="3600" required ng-model="b.seconds"></label>
                        <button class="button button-primary" ng-disabled="$ctrl.busy || renew.$invalid">统一更新</button>
                    </form>
                </div>
            </section>
            <section class="card" ng-if="$ctrl.view">
                <header class="card-header">
                    <div><h2 class="card-title">命中效果</h2><p>按节点显示命中次数和返回值的字节数。启用 ACL 时，缓存命中仍需后端校验权限。</p></div>
                    <label><input type="checkbox" ng-model="$ctrl.history"> 包含已结束的规则</label>
                </header>
                <p class="form-hint" ng-if="!$ctrl.active.length && !$ctrl.history">当前没有生效中的临时规则。</p>
                <div class="diag-scroll" ng-if="$ctrl.active.length || $ctrl.history">
                    <table class="diag-table" aria-label="规则命中效果">
                        <thead><tr><th>规则 / 指纹</th><th>Proxy</th><th>DB / slot</th><th>状态</th><th>值 TTL</th><th>到期时间</th><th>命中 / 未命中</th><th>累计 / 自上次刷新命中率</th><th>命中字节</th><th>填充 / 失效 / 跳过</th><th>操作</th></tr></thead>
                        <tbody><tr ng-repeat="r in ($ctrl.history ? $ctrl.all : $ctrl.active)">
                            <td title="{{r.id}}">{{r.id | limitTo:8}}<br>{{(r.fingerprint | limitTo:12) || '手动'}}</td>
                            <td>{{r.address}}</td><td>{{r.db}} / {{r.slot}}</td><td>{{$ctrl.status[r.status]}}</td><td>{{r.ttl_ms}} ms</td>
                            <td>{{r.expires_ms | date:'MM-dd HH:mm:ss'}}</td><td>{{r.hits}} / {{r.misses}}</td><td>{{r.rate}} / {{r.interval}}</td><td>{{$ctrl.size(r.hit_bytes)}}</td>
                            <td>{{r.stores}} / {{r.invalidations}} / {{r.skipped}}</td>
                            <td><button type="button" class="button button-secondary" ng-if="r.status === 'active'"
                                ng-click="$ctrl.revoke(r)" ng-disabled="$ctrl.busy">撤销此节点</button></td>
                        </tr></tbody>
                    </table>
                </div>
            </section>
        </div>`,
    controller: ['Api', 'Format', '$scope', 'Confirm', function (Api, Format, $scope, Confirm) {
        const ctrl = this;
        const path = '/api/topom/proxy/cache-rules/{xauth}';
        let epoch = 0;
        ctrl.size = Format.bytes;
        ctrl.status = {
            unchanged: '已生效，未重发', unsupported: '旧版不支持', ready: '已连接', confirmed: '已确认', unavailable: '失联', unconfirmed: '未确认，需回读',
            'already configured': '已有规则', 'slot is unstable': 'slot 不稳定', 'too many': '已满',
            'rules changed': '规则已变更', deadline: '检查时钟', active: '生效中', expired: '已到期', revoked: '已撤销'
        };
        ctrl.reset = source => {
            ctrl.source = source;
            ctrl.key = '';
            ctrl.encoding = 'text';
            ctrl.draft = {db: source ? source.db : 0, ttl_ms: 250, seconds: 300, accept_stale: false, target: ''};
        };
        ctrl.load = change => {
            if (ctrl.busy || !ctrl.product) { return; }
            const current = ++epoch;
            ctrl.busy = true;
            ctrl.feedback = ctrl.error = '';
            return Api.request(change ? 'PUT' : 'GET', ctrl.product, path, change).then(view => {
                if (current !== epoch) { return; }
                ctrl.view = view;
                ctrl.page=ctrl.node=null;
                const proxies = view.proxies || [];
                const prev=new Map((ctrl.all||[]).map(r=>[r.token+':'+r.id+':'+r.started_ms,r]));
                ctrl.unavailable = proxies.some(p => !p.broadcast);
                ctrl.all = proxies.flatMap(p => [...(p.rules || []), ...(p.history || [])].map(r => ({...r, address: p.address, token: p.token})));
                const pct=(h,m)=>h>=0 && m>=0 && h+m>0 ? (100*h/(h+m)).toFixed(1)+'%' : '—';
                for (const r of ctrl.all) {
                    const old=prev.get(r.token+':'+r.id+':'+r.started_ms);
                    r.rate=pct(r.hits,r.misses);
                    r.interval=old ? pct(r.hits-old.hits,r.misses-old.misses) : '—';
                }
                ctrl.active = ctrl.all.filter(r => r.status === 'active');
                ctrl.batches = (view.batches || []).map(b => ({...b, nextTTL: b.ttl_ms, seconds: 300}));
                if (change) {
                    ctrl.partial = view.confirmed !== view.targeted;
                    ctrl.feedback = '已确认 ' + view.confirmed + ' / ' + view.targeted + ' 个目标节点。' +
                        (ctrl.partial ? '部分未确认，请刷新后逐节点核对。' : '');
                    if (change.confirm_clear) {
                        const cleared=proxies.filter(p=>p.status==='confirmed' && p.cleared);
                        ctrl.feedback+=' 已清理 '+cleared.reduce((n,p)=>n+p.cleared.removed,0)+' 条，释放驻留计费 '+ctrl.size(cleared.reduce((n,p)=>n+p.cleared.bytes,0))+'，保留规则。';
                    }
                    if (change.operation === 'add') { ctrl.reset(); }
                }
            }).catch(error => {
                if (current !== epoch) { return; }
                ctrl.error = Api.errorMessage(error) + '。请刷新后核对节点状态。';
            }).finally(() => {
                if (current === epoch) { ctrl.busy = false; }
            });
        };
        function encodedKey() {
            let encoded;
            try {
                const raw = ctrl.encoding === 'base64' ? atob(ctrl.key) : String.fromCharCode(...new TextEncoder().encode(ctrl.key));
                if (!raw.length || raw.length > 512) { throw new Error('key length'); }
                encoded = btoa(raw);
            } catch (err) {
                ctrl.error = '请检查键的编码和字节长度。';
                return;
            }
            ctrl.key = '';
            return encoded;
        }
        ctrl.query=(node,after)=>{
            if (ctrl.busy) return;
            if (ctrl.node?.token!==node.token) ctrl.filter={};
            if (!after) ctrl.applied={...ctrl.filter};
            ctrl.node=node;
            ctrl.page=ctrl.pageError=null;
            const q=new URLSearchParams({target:node.token,limit:'50'});
            for (const f of ['db','slot']) if (ctrl.applied[f]!=null) q.set(f,ctrl.applied[f]);
            if (after) q.set('after',after);
            const current=epoch;
            ctrl.busy=true;
            return Api.request('GET',ctrl.product,'/api/topom/proxy/cache-entries/{xauth}?'+q).then(v=>{
                if (current!==epoch) return;
                if (v.revision!==node.revision) { ctrl.pageError='节点版本已变化，请刷新规则。'; return; }
                ctrl.page=v;
            }).catch(e=>{ if (current===epoch) ctrl.pageError=Api.errorMessage(e); })
                .finally(()=>{ if (current===epoch) ctrl.busy=false; });
        };
        ctrl.clear=(operation,target,entry)=>{
            if (ctrl.busy) return;
            const current=epoch;
            const body={operation,target,db:0,accept_stale:false,confirm_clear:true,expected_revision:ctrl.view.revision};
            const details=ctrl.view.proxies.filter(p=>target==='all'||p.token===target).map(p=>p.address);
            if (entry) {
                body.entry_id=entry.entry_id;
                body.db=entry.db;
                details.unshift('DB '+body.db+' · slot '+entry.slot+' · 指纹 '+entry.fingerprint.slice(0,12));
            } else if (operation==='clear_key') {
                body.db=ctrl.draft.db;
                body.key_base64=encodedKey();
                if (!body.key_base64) return;
                details.unshift('DB '+body.db+' · 指定键');
            } else details.unshift('所有 DB · 全部驻留条目');
            ctrl.busy=true;
            Confirm.open({title:'清理缓存并保留规则？',message:'后续读取将回源并可再次填充。批量清理可能增加后端负载，操作可能部分成功。',
                details,danger:true,confirmText:'确认清理'}).then(()=>{
                if (current!==epoch) return;
                ctrl.busy=false;
                return ctrl.load(body);
            },()=>{ if (current===epoch) ctrl.busy=false; });
        };
        ctrl.batch = (b, operation) => {
            if (ctrl.busy) return;
            const current = epoch;
            const revoke = operation === 'revoke_batch';
            const body = {operation, expected_revision:ctrl.view.revision, db:b.db, id:b.id, target:'all', accept_stale:!revoke};
            if (operation === 'expand' && b.needs_key) {
                body.key_base64 = encodedKey();
                if (!body.key_base64) return;
            }
            if (operation === 'renew') Object.assign(body, {ttl_ms:b.nextTTL, seconds:b.seconds});
            const details = ['DB ' + b.db + ' · slot ' + b.slot, ...(b.aliases || [b.id])];
            if (!revoke) details.push(operation === 'renew' ? '值 TTL ' + b.nextTTL + ' ms · 从现在起 ' + b.seconds + ' 秒' :
                '值 TTL ' + b.ttl_ms + ' ms · 原截止时间 ' + new Date(b.expires_ms).toLocaleString());
            ctrl.busy = true;
            Confirm.open({
                title: revoke ? '撤销整批规则？' : operation === 'renew' ? '更新当前批次？' : '扩大到全部已注册代理？',
                message: revoke ? '将清除该批次所有节点的规则和对应缓存值。' : '跨节点修改可能部分成功。请确认业务允许值 TTL 范围内的旧读。',
                details, confirmText:revoke ? '确认整批撤销' : '允许短暂旧值并确认', danger:true
            }).then(() => {
                if (epoch !== current) return;
                ctrl.busy = false;
                return ctrl.load(body);
            }, () => { if (epoch === current) ctrl.busy = false; });
        };
        ctrl.add = () => {
            if (!ctrl.draft.accept_stale || ctrl.busy || !ctrl.key) { return; }
            const encoded = encodedKey();
            if (!encoded) return;
            ctrl.load({...ctrl.draft, operation: 'add', expected_revision: ctrl.view.revision,
                key_base64: encoded, fingerprint: ctrl.source?.id || ''});
            ctrl.draft.accept_stale = false;
        };
        ctrl.revoke = row => ctrl.load({operation: 'revoke', id: row.id, target: row.token, db: row.db,
            accept_stale: false, expected_revision: ctrl.view.revision});
        ctrl.$onChanges = () => {
            epoch++;
            ctrl.busy = false;
            ctrl.view = ctrl.node = ctrl.page = null;
            ctrl.all=[];
            ctrl.batches = [];
            ctrl.history = false;
            ctrl.reset(ctrl.candidate);
            ctrl.load();
        };
        ctrl.$onDestroy = () => { epoch++; ctrl.key = ''; };
        $scope.$on('cluster:refreshRequested', (e, p) => { if (p?.product === ctrl.product) { ctrl.load(); } });
    }]
});

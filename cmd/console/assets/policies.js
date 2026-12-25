'use strict';

consoleApp.constant('PolicySchemas', {
    'read-routing': {
        title:'智能读写分离',routing:true,filter:true,
        hint:'作用于已登记的读命令。观察仅统计命中，执行时跳过本地缓存。多键请求按任一键命中并统一应用规则。只读副本模式在没有合格副本时返回错误，其他模式可回主。',
        defaults:{route:'prefer_replica',primary_weight:1,replica_weight:3,soft_lag_bytes:0,max_lag_bytes:1048576,primary_after_write_ms:0},
        fields:[['route','读路由',[['primary_only','强制读主'],['prefer_replica','优先副本'],['replica_only','只读副本'],['weighted','按权重'],['local_dc_first','同机房副本优先']]],
            ['soft_lag_bytes','开始降权差距 (B)'],['max_lag_bytes','最大复制差距 (B)'],['primary_after_write_ms','写后读主窗口 (ms)'],['primary_weight','主库权重'],['replica_weight','副本总权重']],
        describe:r=>({primary_only:'强制读主',prefer_replica:'优先副本',replica_only:'只读副本',weighted:'主库和副本的读权重 '+r.primary_weight+' / '+r.replica_weight,local_dc_first:'同机房副本优先'}[r.route])+' · '+(r.match?.user||'全部账号')+' · '+(r.match?.command||'读命令'),
        validate:r=>r.route==='replica_only'&&r.primary_after_write_ms?'只读副本与写后读主窗口冲突。':
            r.route==='weighted'&&(!r.primary_weight||!r.replica_weight)?'请设置正权重。':
            r.soft_lag_bytes&&r.soft_lag_bytes>=r.max_lag_bytes?'开始降权差距须小于最大复制差距。':
            r.max_lag_bytes==null||r.max_lag_bytes>1099511627776||r.primary_after_write_ms>60000||r.primary_weight>10000||r.replica_weight>10000?'请核对复制差距、读主窗口及权重范围。':''
    },
    'auto-cache': {
        title:'自动热点缓存', automatic:true,
        hint:'每个 Proxy 独立评估 GET / MGET。按 DB 和非空前缀限定范围，默认观察。执行时全部已注册节点都须同步策略并开启失效广播，灰度范围外的节点也发送匹配的写入失效。',
        defaults:{db:0,window_seconds:10,min_reads:100,max_writes:0,min_hit_percent:30,ttl_ms:200,max_value_bytes:8192,max_keys:16,accept_stale:false},
        fields:[['db','缓存 DB'],['prefix','业务键前缀','text'],['window_seconds','窗口秒数'],['min_reads','窗口最低读取次数'],
            ['max_writes','窗口最多写入次数'],['min_hit_percent','最低命中率 (%)'],['ttl_ms','缓存 TTL (ms)'],['max_value_bytes','最大值字节数'],['max_keys','最多准入键数']],
        describe:r=>'DB '+r.db+' · '+r.prefix+' · 每 '+r.window_seconds+' 秒至少读 '+r.min_reads+' 次、最多写 '+r.max_writes+' 次',
        validate:r=>!r.prefix?.trim()||r.db==null?'请指定缓存 DB 和业务键前缀。':
            r.window_seconds<5||r.window_seconds>60||!r.window_seconds||r.min_reads<2||!r.min_reads||r.max_writes>r.min_reads/4?'窗口为 5 至 60 秒，至少读 2 次，写入上限不得超过最低读取次数的四分之一。':
            r.min_hit_percent>100||r.ttl_ms<10||r.ttl_ms>5000||!r.ttl_ms||!r.max_keys||r.max_keys>128||!r.max_value_bytes||r.max_value_bytes>65536?'请核对命中率、TTL、值大小和键数上限。':
            r.mode==='enforce'&&!r.accept_stale?'执行前请确认业务允许短时间旧读。':''
    },
    'command-control': {
        title:'高危命令管控',
        hint:'认证后、限流前判断。按优先级从高到低，观察与执行各取首条匹配。放行仅豁免本策略，仍需通过命令支持范围和 ACL 检查。',
        filter:true, commands:true, defaults:{action:'deny'},
        fields:[['action','处理动作',[['deny','拒绝'],['allow','例外放行']]],['commands','命令列表','list']],
        describe:r=>(r.action==='deny'?'拒绝 ':'例外放行 ')+(r.commands?.length?r.commands.join('、'):r.match.command),
        validate:r=>!r.commands?.length?'请指定要管控的命令。':r.action==='allow' && (r.match.key || r.match.slot!=null || r.match.group)?
            '例外放行不能限定 Key、slot 或 Group，请改用账号、来源或 DB。':''
    },
    'access-control': {
        title: 'IP 访问控制',
        hint: '按真实 TCP 对端判断新连接。优先级高的规则优先。任一白名单生效后，同一模式未命中的来源默认拒绝。已有连接保持不变。',
        network:true,
        defaults:{action:'deny'},
        fields:[['action','访问动作',[['deny','拒绝指定来源'],['allow','放行指定来源'],['whitelist','白名单'],['group','地址组模板']]],
            ['sources','IP / CIDR 列表','list']],
        describe:r=>({group:'地址组',allow:'放行',deny:'拒绝',whitelist:'白名单'}[r.action])+' · '+[...(r.sources || []),...(r.groups || [])].join('、'),
        validate:r=>!r.sources?.length && !r.groups?.length?'请填写来源或选择已有地址组。':''
    },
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

consoleApp.component('policyCenter', {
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
                        <label ng-if="!$ctrl.isGroup()" class="form-label">优先级<input class="form-control" type="number" min="0" max="1000000" ng-model="$ctrl.draft.priority"></label>
                        <label ng-if="!$ctrl.isGroup()" class="form-label">运行模式<select class="form-control" ng-model="$ctrl.draft.mode">
                            <option value="observe">仅观察</option><option value="enforce">执行</option></select></label>
                        <label ng-if="!$ctrl.isGroup()" class="form-label">生效时间（本地）<input class="form-control" type="datetime-local" step="1" ng-model="$ctrl.start"></label>
                        <label ng-if="!$ctrl.isGroup()" class="form-label">失效时间（可选）<input class="form-control" type="datetime-local" step="1" ng-model="$ctrl.end"></label>
                        <button type="button" class="button button-secondary" ng-if="!$ctrl.isGroup()" ng-click="$ctrl.temporary()">限时 30 分钟</button>
                    </div>
                    <div class="diag-controls" ng-if="!$ctrl.isGroup()">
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
                        <label class="form-label" ng-if="!$ctrl.schema.commands">命令<input class="form-control" ng-model="$ctrl.draft.match.command" placeholder="GET"></label>
                        <label class="form-label" ng-if="!$ctrl.schema.routing">读写类型<select class="form-control" ng-model="$ctrl.draft.match.access">
                            <option value="">不限</option><option value="read">读</option><option value="write">写</option>
                        </select></label>
                        <label class="form-label">Key 匹配<select class="form-control" ng-model="$ctrl.draft.match.key_type">
                            <option value="exact">精确</option><option value="prefix">前缀</option><option value="glob">单个 * 通配</option>
                        </select></label>
                        <label class="form-label">Key<input class="form-control" ng-model="$ctrl.draft.match.key" ng-trim="false"></label>
                        <label><input type="checkbox" ng-model="$ctrl.draft.match.key_base64"> Base64</label>
                        <label class="form-label">slot<input class="form-control" type="number" min="0" max="1023" ng-model="$ctrl.draft.match.slot"></label>
                        <label class="form-label">Group<input class="form-control" type="number" min="1" max="9999" ng-model="$ctrl.draft.match.group"></label>
                    </div>
                    <div class="diag-controls">
                        <label class="form-label" ng-repeat="field in $ctrl.schema.fields">{{field[1]}}
                            <input ng-if="!field[2]" class="form-control" type="number" min="0" ng-model="$ctrl.draft[field[0]]">
                            <input ng-if="field[2]==='text'" class="form-control" ng-model="$ctrl.draft[field[0]]">
                            <input ng-if="field[2]==='list'" class="form-control" ng-list placeholder="多项用英文逗号分隔" ng-model="$ctrl.draft[field[0]]">
                            <select ng-if="field[2] && field[2]!=='text' && field[2]!=='list'" class="form-control" ng-model="$ctrl.draft[field[0]]"
                                ng-options="v[0] as v[1] for v in field[2]"></select>
                        </label>
                    </div>
                    <div ng-if="$ctrl.schema.routing">
                        <label><input type="checkbox" ng-model="$ctrl.draft.read_only_lua"> 允许有键 EVAL_RO 和 EVALSHA_RO 按规则选副本</label>
                        <p class="form-hint">开始降权差距为 0 时只按最大差距筛选。填入正值后，在两个阈值间逐步降为零。异常后每份新健康样本恢复 25% 基础权重。</p>
                        <p class="form-hint">权重仅在按权重模式生效，范围 1 至 10000。写后读主窗口仅限本连接，最长 60000 ms。账号仍需通过后端 ACL，读路由不授予或撤销写权限。</p>
                    </div>
                    <div ng-if="$ctrl.schema.automatic">
                        <p class="form-hint">窗口 5 至 60 秒。只统计 512 字节内的键。读取次数低于准入门槛的一半、写入超限、值不合格或命中率不足时退出。TTL 10 至 5000 ms，单值最多 64 KiB。前缀随策略版本保存，请避免填写敏感信息。</p>
                        <label ng-if="$ctrl.draft.mode==='enforce'"><input type="checkbox" ng-model="$ctrl.draft.accept_stale"> 业务允许短时间旧读，已评估失效广播和回源负载</label>
                    </div>
                    <div ng-if="$ctrl.schema.commands">
                        <p class="form-hint">命令用英文逗号分隔。可用 CLIENT|KILL、@script、@write、@read、@unknown 或 @all。禁用的命令不能通过例外放行。多键拒绝按任一命中处理。</p>
                        <div class="diag-controls">
                            <button type="button" class="button button-secondary" ng-click="$ctrl.draft.commands=['DEL','UNLINK','GETDEL']">填入删除命令</button>
                            <button type="button" class="button button-secondary" ng-click="$ctrl.draft.commands=['@script']">填入脚本命令</button>
                            <button type="button" class="button button-secondary" ng-click="$ctrl.draft.commands=['HGETALL','SMEMBERS','LRANGE','ZRANGE']">填入批量读取</button>
                            <button type="button" class="button button-secondary" ng-click="$ctrl.draft.commands=['CLIENT|KILL']">填入连接终止</button>
                        </div>
                    </div>
                    <div ng-if="$ctrl.schema.network">
                        <p class="form-hint">用英文逗号分隔 IPv4、IPv6 或规范 CIDR。地址组模板可被多条规则引用，修改后所有引用同时生效。</p>
                        <div class="diag-controls" ng-if="$ctrl.isGroup()">
                            <button type="button" class="button button-secondary" ng-click="$ctrl.draft.sources=['127.0.0.0/8','::1']">填入本机回环</button>
                            <button type="button" class="button button-secondary" ng-click="$ctrl.draft.sources=['10.0.0.0/8','172.16.0.0/12','192.168.0.0/16']">填入 IPv4 私网</button>
                        </div>
                        <div class="diag-controls" ng-if="!$ctrl.isGroup()">
                            <label ng-repeat="g in $ctrl.groups"><input type="checkbox" ng-model="$ctrl.selectedGroups[g.id]"> 地址组 {{g.id}}</label>
                            <label class="form-label">试算来源 IP<input class="form-control" ng-model="$ctrl.testIP" placeholder="192.0.2.1"></label>
                            <button class="button button-secondary" type="button" ng-click="$ctrl.save(true)" ng-disabled="$ctrl.busy || editor.$invalid || !$ctrl.testIP">试算草稿</button>
                        </div>
                        <div ng-if="$ctrl.trial">
                            <p class="form-hint">上次试算 · {{$ctrl.trial.ip}} · 包含当时草稿，按当前时间判断。修改后请重新试算。</p>
                            <div ng-repeat="p in $ctrl.view.proxies">{{p.address}} · {{$ctrl.trial.data[p.token].allowed ? '执行放行' : '执行拒绝'}}
                                {{$ctrl.trial.data[p.token].rule || '默认'}} {{$ctrl.trial.data[p.token].fallback ? '· 白名单外' : ''}}
                                {{$ctrl.trial.data[p.token].would_deny ? '· 观察将拒绝' : ''}}</div>
                        </div>
                    </div>
                    <div class="diag-controls">
                        <button class="button button-primary" type="submit" ng-disabled="editor.$invalid || $ctrl.busy">预览变更</button>
                        <button class="button button-secondary" type="button" ng-click="$ctrl.draft=null" ng-disabled="$ctrl.busy">取消编辑</button>
                        <span class="form-hint" ng-if="!$ctrl.isGroup()">时间留空时立即生效、长期有效。</span>
                    </div>
                </form>
                <p class="form-hint" ng-if="$ctrl.view && !$ctrl.view.rules.length && !$ctrl.draft">尚无规则。建议先选单节点观察，确认命中范围后再执行。</p>
                <div class="diag-scroll" ng-if="$ctrl.view.rules.length && !$ctrl.draft">
                    <table class="diag-table" aria-label="当前策略"><thead><tr><th>规则 / 优先级</th><th>模式</th><th>范围</th><th>条件与额度</th><th>有效期</th><th>操作</th></tr></thead>
                        <tbody><tr ng-repeat="r in $ctrl.view.rules track by r.id">
                            <td>{{r.id}} · {{r.priority || 0}}</td><td>{{r.action==='group' ? '模板' : r.disabled ? '已停用' : r.mode==='enforce' ? '执行' : '仅观察'}}</td>
                            <td>{{r.targets.length ? r.targets.length + ' 个节点' : '全部节点'}}</td>
                            <td><details><summary>{{$ctrl.describe(r)}}</summary><pre>{{r | json}}</pre></details></td>
                            <td>{{$ctrl.date(r.starts_at) || '立即'}} 至 {{$ctrl.date(r.expires_at) || '长期'}}</td>
                            <td><button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.edit(r)">编辑</button>
                                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-if="r.action!=='group'" ng-click="$ctrl.toggle(r)">{{r.disabled ? '启用' : '停用'}}</button>
                                <button class="button button-secondary" ng-disabled="$ctrl.busy" ng-click="$ctrl.remove(r)">删除</button></td>
                        </tr></tbody>
                    </table>
                </div>
            </section>
            <section class="card" ng-if="$ctrl.view">
                <header class="card-header"><div><h2 class="card-title">节点执行结果与计数</h2>
                    <p>已同步 {{$ctrl.ready}} / {{$ctrl.view.proxies.length}} 个节点。命中与拒绝按规则在当前进程内累计。</p></div>
                    <button class="button button-secondary" ng-disabled="$ctrl.busy || $ctrl.draft || !$ctrl.view.revision" ng-click="$ctrl.publish('重新同步', {retry:true})">重新同步</button>
                </header>
                <p ng-if="$ctrl.ready!==$ctrl.view.proxies.length" class="inline-alert inline-alert--warning" role="alert">目标版本已保存，部分节点未确认。请检查版本与管理端口后补发。</p>
                <div class="diag-scroll" ng-if="$ctrl.schema.automatic">
                    <p class="form-hint">等待授权时请核对所有节点在线状态、策略版本、Core 回调地址和失效广播。资格到期或出现广播故障会暂停执行。候选表满时跳过新键。</p>
                    <table class="diag-table" aria-label="自动缓存节点执行结果">
                        <thead><tr><th>节点 / 版本</th><th>规则 / 状态</th><th>合格读 / 写</th><th>预计准入</th><th>当前 / 累计准入</th><th>命中</th><th>超大值 / 溢出</th><th>退出</th></tr></thead>
                        <tbody ng-repeat="p in $ctrl.view.proxies track by p.token">
                            <tr ng-repeat="c in p.counters.length ? p.counters : [null]">
                                <td>{{p.address}} · {{p.revision==null?'—':'#'+p.revision}}<br>{{$ctrl.states[p.status]}}</td>
                                <td>{{c.id || '—'}} · {{$ctrl.autoStates[c.automatic.state] || '—'}}
                                    <details ng-if="c.automatic.keys.length"><summary>当前热点</summary>
                                        <div ng-repeat="k in c.automatic.keys">{{k.fingerprint | limitTo:12}} · slot {{k.slot}} · {{k.hits}} 次命中 / {{k.misses}} 次未命中</div>
                                    </details>
                                </td>
                                <td>{{c.matched}} / {{c.automatic.writes}}</td>
                                <td>{{c.automatic.would_admit}}</td>
                                <td>{{c.automatic.eligible}} / {{c.automatic.admitted}}</td>
                                <td>{{c.automatic.hits}}</td>
                                <td>{{c.automatic.too_large}} / {{c.saturated || 0}}</td>
                                <td>{{c.automatic.retired}} <div ng-repeat="(why,n) in c.automatic.exit_reasons">{{$ctrl.autoReasons[why] || $ctrl.autoStates[why] || why}} {{n}}</div></td>
                            </tr>
                        </tbody>
                    </table>
                </div>
                <div ng-if="$ctrl.schema.routing" class="diag-scroll">
                    <p class="form-hint">命中按客户端请求统计。主库和副本的命令数按实际转发次数统计，分片拆分会增加次数。策略更新后重新计数。</p>
                    <table class="diag-table" aria-label="读流量分布">
                        <thead><tr><th>Proxy / 版本</th><th>规则</th><th>命中</th><th>主库</th><th>副本</th><th>同机房副本</th><th>受降权影响</th><th>回主</th><th>拒绝</th></tr></thead>
                        <tbody ng-repeat="p in $ctrl.view.proxies track by p.token">
                            <tr ng-repeat="c in p.counters.length ? p.counters : [null]"><td>{{p.address}} · #{{p.revision}} {{$ctrl.states[p.status]}}</td><td>{{c.id||'—'}}</td>
                                <td>{{c.matched}}</td><td>{{c.reads.primary}}</td><td>{{c.reads.replica}}</td><td>{{c.reads.local}}</td><td>{{c.reads.reduced}}</td><td>{{c.reads.fallback}}</td><td>{{c.rejected}}</td></tr>
                        </tbody>
                    </table>
                    <table class="diag-table" aria-label="副本采样">
                        <thead><tr><th>Proxy</th><th>Group</th><th>副本</th><th>采样状态</th><th>基础权重</th><th>本地失败</th><th>复制差距 (B)</th><th>同机房</th><th>读请求</th></tr></thead>
                        <tbody ng-repeat="p in $ctrl.view.proxies track by p.token">
                            <tr ng-if="!p.replicas.length"><td>{{p.address}}</td><td colspan="8">暂无副本样本</td></tr>
                            <tr ng-repeat="n in p.replicas"><td>{{p.address}}</td><td>{{n.group}}</td><td>{{n.address}}</td>
                                <td>{{$ctrl.nodeStates[n.state]||n.state}}</td>
                                <td><progress ng-if="n.weight_percent!=null" max="100" value="{{n.weight_percent}}" aria-label="副本基础权重"></progress> {{n.weight_percent==null?'—':n.weight_percent+'%'}}</td>
                                <td>{{n.failures}}</td><td>{{n.state==='ready'?n.lag_bytes:'—'}}</td><td>{{n.local?'是':'否'}}</td><td>{{n.reads}}</td></tr>
                        </tbody>
                    </table>
                </div>
                <div class="diag-scroll" ng-if="!$ctrl.schema.automatic && !$ctrl.schema.routing"><table class="diag-table" aria-label="策略节点执行结果">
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
        c.nodeStates={probation:'等待重新确认',ready:'样本有效',unavailable:'探测不可用',identity:'复制历史不符',sync:'加载或同步中',offset:'偏移不可比',topology:'拓扑变化',upstream:'上游不符',stale:'样本过期',disconnected:'复制中断'};
        c.autoStates={active:'执行中',observe:'仅观察',waiting:'等待授权',inactive:'有效期外',outside:'灰度外',unavailable:'容量或 DB 不可用'};
        c.autoReasons={cold:'降温',writes:'写入超限',hit_rate:'命中率低',slot:'slot 变化',value:'值不合格'};
        c.kind = 'rate-limit';
        c.states = {ready: '已同步', behind: '版本落后', conflict: '版本冲突', unsupported: '旧版不支持'};
        c.date = v => v ? new Date(v * 1000).toLocaleString() : '';
        c.isGroup = () => c.schema.network && c.draft?.action==='group';
        c.describe = r => c.schema.describe ? c.schema.describe(r) : c.schema.fields.filter(f => r[f[0]]).map(f => f[1] + ' ' + r[f[0]]).join(' · ') || '查看详情';
        c.load = body => {
            const id = ++epoch;
            c.busy = true;
            c.error = '';
            return Api.request(body ? 'PUT' : 'GET', c.product, '/api/topom/policies/{xauth}/' + c.kind, body).then(v => {
                if (id !== epoch) return;
                c.view = v;
                c.groups = v.rules.filter(r=>r.action==='group');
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
            c.trial = null;
            c.testIP = '';
            c.selectedGroups = Object.create(null);
            (r?.groups || []).forEach(g=>{ c.selectedGroups[g]=true; });
            c.draft = angular.copy(r || {id: '', mode: 'observe', priority: 0, ...c.schema.defaults});
            if (c.schema.filter) c.draft.match = {access: '', key_type: 'exact', ...c.draft.match};
            if (c.schema.commands && c.draft.match.command) {
                c.draft.commands=[c.draft.match.command];
                delete c.draft.match.command;
            }
            if (c.schema.automatic) c.draft.accept_stale=false;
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
                title: action + '？', message: c.schema.title + ' · 当前版本 #' + c.view.revision + '。请核对适用范围与运行模式。' + (c.schema.routing?'副本可能返回旧数据，严格副本模式可能拒绝读取。':'') + (c.schema.automatic ? '执行模式将自动缓存符合前缀的热点，可能在 TTL 内返回旧值。' : '') + (c.schema.network ? '启用执行白名单会拒绝未命中的新连接，修改模板将同时影响所有引用规则。' : ''),
                details: preview || body.rules || '向所有节点重发已保存的版本，不更新额度。',
                danger: true, confirmText: '确认发布'
            }).then(() => { if (id === epoch) return c.load(body); }, () => { if (id === epoch) c.busy = false; });
        };
        c.toggle = r => c.publish((r.disabled ? '启用 ' : '停用 ') + r.id, {rules: c.view.rules.map(x => x === r ? {...r, disabled: !r.disabled} : x)});
        c.remove = r => c.publish('删除 ' + r.id, {rules: c.view.rules.filter(x => x !== r)});
        c.save = trial => {
            const clean = o => Object.fromEntries(Object.entries(o).filter(([, v]) => v != null && v !== ''));
            const r = clean(c.draft);
            if (r.match) {
                r.match = clean(r.match);
                if (!r.match.key) { delete r.match.key_type; delete r.match.key_base64; }
            }
            r.starts_at = c.start ? Math.floor(c.start.getTime() / 1000) : 0;
            r.expires_at = c.end ? Math.floor(c.end.getTime() / 1000) : 0;
            r.targets = c.scope === 'selected' ? Object.keys(c.targets).filter(k => c.targets[k]) : [];
            if (c.isGroup()) {
                Object.assign(r,{mode:'observe',priority:0,targets:[],starts_at:0,expires_at:0});
                delete r.groups;
                delete r.disabled;
            } else if (c.schema.network) r.groups=Object.keys(c.selectedGroups).filter(g=>c.selectedGroups[g]);
            if (!c.isGroup() && c.scope === 'selected' && !r.targets.length) { c.error = '请至少选择一个节点。'; return; }
            if (r.expires_at && r.expires_at <= r.starts_at) { c.error = '失效时间必须晚于生效时间。'; return; }
            if (!c.editing && c.view.rules.some(x => x.id === r.id)) { c.error = '规则 ID 已存在。'; return; }
            c.error = c.schema.validate(r);
            if (c.error) return;
            const rules = c.editing ? c.view.rules.map(x => x.id === r.id ? r : x) : [...c.view.rules, r];
            if (trial && c.schema.network) {
                const id=epoch, ip=c.testIP;
                c.busy=true;
                c.trial=null;
                return Api.request('POST',c.product,'/api/topom/access-preview/{xauth}',{ip,rules}).then(data=>{
                    if (id===epoch) c.trial={ip,data};
                }).catch(e=>{ if (id===epoch) c.error=Api.errorMessage(e); })
                    .finally(()=>{ if (id===epoch) c.busy=false; });
            }
            return c.publish('发布规则 ' + r.id, {rules}, [r]);
        };
    }]
});

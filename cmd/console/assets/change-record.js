'use strict';

// 变更单只消费页面已有事实。禁止复制确认框正文、任意 API 对象或操作日志。
consoleApp.factory('ChangeRecords', ['Api', function (Api) {
    const flows = {
        scale: {
            title:'slot 分配与扩缩容', impact:'迁移可能增加后端读写和尾延迟，部分 slot 在变更中受限。',
            prerequisites:['核对当前 1024 个 slot、目标组余量、复制与备份','复核计划与已有动作是否冲突'],
            steps:['保留变更前 slot 表并预览目标分布','按批执行，观察进度与错误','复查入口路由、数据与容量'],
            stop:'计划变化或部分 Proxy 尚未确认时暂停新增批次。仅移除能安全撤销的等待项，已迁移出的 slot 需另做反向计划。',
            verify:['逐个 slot 归属和所有入口路由一致','业务样本、延迟和容量回到约定范围']
        },
        failover: {
            title:'主库计划切换', impact:'短时锁定 slot。未排空的请求和异步复制可能造成写入不确定。',
            prerequisites:['确认业务停写、原主库的隔离措施和候选复制历史','核对选主方、所有入口和未完成任务'],
            steps:['核对受影响的组和副本','发起一次切换并等待结果','核实节点实际角色与路由后再恢复写入'],
            stop:'执行结果未知时继续停写并核对，禁止直接重复提升。仅在确认原主库和复制历史满足条件后按原主库恢复流程处理。',
            verify:['单一可写主库和各入口路由均已确认','副本重新跟随，未确认写入已完成对账']
        },
        rollout: {
            title:'入口分批维护', impact:'排空和进程切换会触发应用重连，剩余入口承接流量。',
            prerequisites:['核对目标顺序和最低在线数','验证剩余容量、应用重连及旧构建可用性'],
            steps:['复核本轮目标与预检','一次仅维护一台并等待恢复','检查新连接和实际路由后再继续'],
            stop:'任一入口不确定时停止后续批次，隔离异常入口并核对进程。必要时在原受控流程恢复上一构建。',
            verify:['逐台确认实际版本、路由和在线数','排空连接已重建，真实请求符合预算']
        },
        migration: {
            title:'数据迁移与切流核对', impact:'目标数据可能被覆盖。清空目标会影响全部 DB，过滤不能保护目标已有数据。',
            prerequisites:['复核源、目标、权限、DB、过滤范围和重名策略','确认目标备份、容量与可回退窗口'],
            steps:['确认预检和任务范围','观察全量、增量与各分片的同步进度','停写排空后校验并人工决定切流'],
            stop:'缺键、差异或无法确认同步进度时保持原入口。停止任务不会撤销已写数据，回切前必须核对两侧新增写入。',
            verify:['写入已冻结，逐分片进度和校验范围已确认','应用抽样、TTL、账目与回退条件已核实']
        },
        pitr: {
            title:'原地 PITR 闪回', impact:'关闭目标主库并截断 AOF，截断点后的更新有丢失风险。',
            prerequisites:['核实同机、PID 空间、外部拉起、AOF 时间线和备份','确认无 Sentinel 干预，停写并复核时间与时区'],
            steps:['记录目标与截断时刻','确认任务阶段和快照','核对拉起、复制、路由和业务'],
            stop:'状态未知时保留快照与 AOF，不重复截断。隔离并核对文件和进程，依赖可信备份另行恢复。',
            verify:['服务和复制已恢复，确认 AOF 与路由','已核对业务恢复点、丢失区间和未知写入']
        },
        parameters: {
            title:'参数变更', impact:'不同参数可能在新连接或下一批次才生效，入口之间可能暂时不一致。',
            prerequisites:['核对当前修订、覆盖范围与生效方式','保留原有配置和端到端样本'],
            steps:['检查差异与目标','确认变更后回读修订','逐节点核对实际生效和错误率'],
            stop:'修订冲突先重新读取。部分失败先核对已生效节点，按历史修订回退或移除覆盖，再验证新连接。',
            verify:['节点返回的结果和实际值已逐项核对','新连接或新批次符合预期，业务指标正常']
        }
    };
    const enums = new Set(('ready accepted pending unconfirmed switched kept unknown review scheduled running done failed '+
        'expired succeeded cancelled canceled stopped rejected partial interrupted queued paused syncing validating '+
        'checking_prereq checking_feasibility shutting_down snapshotting truncating restarting waiting_load resyncing_replicas '+
        'sentinel direct manual sync scan rewrite skip panic equal different none active completed').split(' '));
    const count = x => Number.isSafeInteger(x) && x>=0 ? x : null;
    const flag = x => typeof x==='boolean'?x:null;
    const state = x => enums.has(x)?x:null;
    const length = a => Array.isArray(a)?a.length:null;

    function project(kind, plan, v) {
        switch(kind){
        case 'scale':{
            const s=plan?v.summary:v;
            const facts={'本轮已上报 slot':count(s?.reported),'已分配 slot':count(s?.assigned),'未分配 slot':count(s?.offline),
                '待处理动作':count(s?.pending),'非终态动作':count(s?.active)};
            if (plan) {
                facts['计划 slot 数']=count(v.total);
                if (v.from!==undefined) facts['来源组']=count(v.from);
                if (v.beg!==undefined) {facts['起始 slot']=count(v.beg);facts['结束 slot']=count(v.end);}
                facts['目标组数']=length(v.groups);
                if (Array.isArray(v.groups)) {
                    facts['按目标组统计']=v.groups.slice(0,32).map(g=>'G'+(count(g.gid)??'?')+' × '+(count(g.count)??'?')).join('、');
                    facts['省略组数']=Math.max(0,v.groups.length-32);
                }
            }
            return facts;
        }
        case 'failover': return plan?
            {'Group':count(v.group),'选主方式':state(v.mode),'副本数':count(v.replicas),'影响 slot 数':count(v.slots),'入口数':count(v.proxies),'检查结果':state(v.status)}:
            {'Group':count(v.id),'当前成员数':length(v.servers),'切换回执':state(v.receipt),'仍有待核对计划':!!v.promoting?.planned,
             '主库观测':v.haState==='OK'?'一致':v.haState==='CONFLICT'?'冲突':'未知'};
        case 'rollout': return plan?
            {'计划入口数':count(v.targets),'预检可用数':count(v.available),'最低在线数':count(v.min_online),'排空秒数':count(v.drain_seconds),'复核秒数':count(v.verify_seconds)}:
            {'维护入口数':length(v.targets),'任务状态':state(v.state),'进度百分比':count(v.progress),'尝试次数':count(v.attempt)};
        case 'migration':return plan?
            {'迁移模式':state(v.mode),'重名处理':state(v.behavior),'清空全部目标 DB':flag(v.clear),'过滤条件种类':count(v.filters),'每分片重连上限':count(v.reconnect)}:
            {'迁移模式':state(v.mode),'任务状态':state(v.state),'读取数':count(v.stats?.read_count),'写入数':count(v.stats?.write_count),
             '校验状态':state(v.check_state),'相同':count(v.equal),'差异':count(v.different),'不确定':count(v.uncertain),
             '任务结束':flag(v.checks?.finished),'排空确认':flag(v.checks?.drained),'拓扑通过':flag(v.checks?.topology),'校验通过':flag(v.checks?.verification),
             '分片数':length(v.checkpoints),'已确认分片':Array.isArray(v.checkpoints)?v.checkpoints.filter(x=>x.confirmed===true).length:null};
        case 'pitr':return plan?
            {'截断时刻（Unix 秒）':count(v.truncate_ts),'作用主库数':1}:
            {'Group':count(v.group_id),'截断时刻（Unix 秒）':count(v.truncate_ts),'任务状态':state(v.state),'已记录步骤':length(v.steps),
             '成功步骤':Array.isArray(v.steps)?v.steps.filter(x=>x.status==='done').length:null};
        case 'parameters': {
            const facts={'配置修订':count(v.revision),'覆盖规则数':length(v.rules),
                '入口数':length(v.nodes?.filter(n=>n.component==='proxy')),
                '就绪入口数':length(v.nodes?.filter(n=>n.component==='proxy'&&n.status==='ready')),
                '当前差异参数数':length(v.inconsistent)};
            if(plan){facts['变更项数']=count(v.changes);facts['目标规则数']=count(v.next);facts['仅重新同步']=flag(v.resync);}
            return facts;
        }
        }
    }

    function capture(kind, phase, product, source) {
        const plan=phase==='plan', flow=flows[kind];
        const facts=project(kind,plan,source);
        const rawRole=Api.account?Api.role(product):'';
        const role=['admin','operator','reader','auditor','dba'].includes(rawRole)?rawRole:'unknown';
        return {
            format:1, kind, phase:plan?'plan':'observation', mock:Api.isMock(), captured_at:new Date().toISOString(),
            reviewer_role:role, title:flow.title, facts,
            unknown_fields:Object.keys(facts).filter(k=>facts[k]===null),
            impact:flow.impact, prerequisites:flow.prerequisites, steps:flow.steps, stop_and_recover:flow.stop,
            manual_checks:flow.verify.map(label=>({label,checked:false})),
            limit:plan?'提交前快照，未记录执行结果。':'当前页面快照，不自动认定上次变更成功。人工勾选不替代审计和业务验收。'
        };
    }

    // JSON 格式 1 的字段名与 unknown_fields 需要保持兼容，页面与 Markdown 共用显示名称。
    const labels={'非终态动作':'尚未结束的操作','切换回执':'切换结果'};
    const label=key=>Object.hasOwn(labels,key)?labels[key]:key;

    function display(x) {
        return x===null?'未知':x===true?'是':x===false?'否':String(x);
    }

    function markdown(r){
        const section=(title,items)=>['','## '+title,'',...items.map(x=>'- '+x)];
        return ['# '+r.title+' · '+(r.phase==='plan'?'操作计划':'结果核对'),'',r.limit,
            ...section('记录范围',[(r.mock?'Mock 演练':'控制台')+' · '+r.captured_at,'记录人角色 '+r.reviewer_role,
                '本地对照编号 '+(r.reference||'未填写')]),
            ...section('已采集事实',Object.entries(r.facts).map(([k,x])=>label(k)+'　'+display(x))),
            ...section('影响',[r.impact]),...section('前置条件',r.prerequisites),...section('操作顺序',r.steps),
            ...section('停止与恢复',[r.stop_and_recover]),
            ...section('人工核对',r.manual_checks.map(x=>(x.checked?'[x] ':'[ ] ')+x.label)),''].join('\n');
    }
    return {capture,display,label,markdown};
}]);

consoleApp.component('changeRecord', {
    bindings:{kind:'@',phase:'@',product:'<',source:'<',identity:'<'},
    template:`
        <div class="change-record" ng-if="$ctrl.source">
            <button type="button" class="text-button" ng-click="$ctrl.toggle()" ng-attr-aria-expanded="{{!!$ctrl.record}}">{{$ctrl.record?'收起记录':$ctrl.phase==='plan'?'预览操作计划':'生成结果核对单'}}</button>
            <section class="change-body" ng-if="$ctrl.record" aria-label="变更记录预览">
                <h3>{{$ctrl.record.title}} · {{$ctrl.phase==='plan'?'操作计划':'结果核对'}}</h3>
                <p>{{$ctrl.product}} · {{$ctrl.record.mock?'Mock 演练':'控制台'}} · {{$ctrl.record.captured_at | date:'yyyy-MM-dd HH:mm:ss':'UTC'}} UTC · 收起再打开可重新取样</p>
                <dl class="change-facts" aria-label="已采集事实">
                    <div ng-repeat="x in $ctrl.rows" ng-class="{'is-wide':x.wide}">
                        <dt>{{x.key}}</dt><dd ng-class="{'is-unknown':x.unknown}">{{x.value}}</dd>
                    </div>
                </dl>
                <p><b>影响</b>　{{$ctrl.record.impact}}</p>
                <p><b>停止与恢复</b>　{{$ctrl.record.stop_and_recover}}</p>
                <details class="change-steps">
                    <summary>前置条件与操作顺序</summary>
                    <ul><li ng-repeat="item in $ctrl.record.prerequisites">{{item}}</li></ul>
                    <ol><li ng-repeat="item in $ctrl.record.steps">{{item}}</li></ol>
                </details>
                <p>{{$ctrl.record.limit}}</p>
                <label class="form-label">对照编号（可选，最多 12 位数字）
                    <input class="form-control" type="text" inputmode="numeric" maxlength="12" ng-model="$ctrl.reference" ng-change="$ctrl.render()">
                </label>
                <label class="change-check" ng-repeat="x in $ctrl.record.manual_checks"><input type="checkbox" ng-model="x.checked" ng-change="$ctrl.render()"> {{x.label}}</label>
                <details>
                    <summary>查看完整 Markdown</summary>
                    <pre class="report-preview">{{$ctrl.preview}}</pre>
                </details>
                <p class="form-hint">集群、账号、地址和原始配置不写入文件。分享前请检查组号、规模、时间和编号。</p>
                <div class="card-actions">
                    <button type="button" class="button button-secondary" ng-click="$ctrl.save('md')">导出 Markdown</button>
                    <button type="button" class="button button-secondary" ng-click="$ctrl.save('json')">导出脱敏 JSON</button>
                </div>
            </section>
        </div>`,
    controller:['ChangeRecords','$window',function(Records,win){
        const c=this;
        c.$onChanges=changes=>{
            if (changes.product||changes.kind||changes.identity||changes.phase||!c.source){c.record=null;c.reference='';}
        };
        c.toggle=()=>{
            if(c.record){c.record=null;return;}
            c.record=Records.capture(c.kind,c.phase,c.product,c.source);
            c.rows=Object.entries(c.record.facts).map(([key,value])=>({
                key:Records.label(key), value:Records.display(value), unknown:value===null, wide:key==='按目标组统计'
            }));
            c.render();
        };
        c.render=()=>{
            c.reference=(c.reference||'').replace(/[^0-9]/g,'').slice(0,12);
            c.record.reference=c.reference;
            c.preview=Records.markdown(c.record);
        };
        c.save=ext=>{
            const r=c.record;
            if(!r)return;
            const md=ext==='md', link=win.document.createElement('a');
            link.download='kibikv-'+r.kind+'-'+r.phase+'-'+r.captured_at.replace(/[^0-9]/g,'')+'.'+ext;
            link.href=win.URL.createObjectURL(new Blob([md?c.preview:JSON.stringify(r,null,2)],
                {type:md?'text/markdown;charset=utf-8':'application/json'}));
            link.click();
            win.setTimeout(()=>win.URL.revokeObjectURL(link.href),1000);
        };
    }]
});

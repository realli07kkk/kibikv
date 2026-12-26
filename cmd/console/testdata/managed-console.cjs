'use strict';

// 只模拟交互边界，直接运行发布给 Console 的服务和控制器。
const assert = require('node:assert/strict');
const controllers = {};
const factories = {};
global.consoleApp = {
    config() {},
    factory(name, options) { factories[name] = options.at(-1); },
    component(name, options) { controllers[name] = options.controller.at(-1); }
};
global.angular = {noop() {}, module: () => consoleApp};
require('../assets/console.js');
require('../assets/change-record.js');
require('../assets/tasks.js');
require('../assets/core-ha.js');

const apiService = factories.Api(null, {location:{search:''}});
assert.equal(apiService.errorMessage({status:403,data:'unknown product\n'}),'找不到该集群，请刷新集群列表');
assert.equal(apiService.errorMessage({status:403,data:'access denied'}),'当前账号没有此集群或这项操作的权限');
assert.equal(apiService.errorMessage({data:{message:'invalid product or role'}}),'集群名称或角色无效');
assert.equal(apiService.errorMessage({data:{error:'future_error'}}),'future_error');
const records = factories.ChangeRecords(apiService);
const result = records.capture('failover','observation','orders',{receipt:'switched'});
assert.equal(result.facts['切换回执'],'switched');
assert.match(records.markdown(result),/切换结果　switched/);
const scale = records.capture('scale','observation','orders',{});
assert.ok(scale.unknown_fields.includes('非终态动作'));
assert.match(records.markdown(scale),/尚未结束的操作　未知/);

const interval = Object.assign(() => 1, {cancel() {}});
const scope = {$on() {}};
const dialogs = [];
const confirm = {open: d => { dialogs.push(d); return Promise.resolve(); }};
const calls = [];
const w = {id:'health-01', scheduled_at:1700000000, version:7, state:'review',
    node:'core-b', epoch:3, definition_version:2};
const definition = {version:19, definition_version:2, state:'running', last_window:w.scheduled_at};
const report = {shared:true, epoch:5, status:'ready', tasks:[], windows:[w], definitions:{[w.id]:definition}};
const overview = {cluster_name:'orders', cluster_id:'id', generation:1, confirmed:true,
    node_id:'core-a', leader:{node_id:'core-a',epoch:5}, leader_ready:true};
const api = {
    isMock: () => false,
    role: () => 'admin',
    errorMessage: () => 'failed',
    request(method, product, path, data) {
        calls.push({method,product,path,data});
        if (method==='PUT') return Promise.resolve({state:'committed'});
        return Promise.resolve(path.includes('leadership') ? overview : report);
    }
};
const flush = () => new Promise(resolve=>setImmediate(resolve));
async function check() {
    const task = {product:'orders'};
    controllers.tasksPage.call(task,api,confirm,interval,scope);
    task.$onChanges();
    await flush();
    assert.equal(task.review,1);
    assert.deepEqual(Object.keys(task.availableKinds).sort(),['health','proxy-probe','rebalance-preview']);
    assert.equal(task.unresolved({state:'succeeded',notification:{state:'unknown'}}),true);

    assert.equal(task.status('claimed'),'已领取');
    assert.equal(task.status('skipped'),'已跳过');
    assert.equal(task.status('confirmed'),'结果已确认');
    assert.equal(task.status('not_sent'),'未发送');
    assert.equal(task.status('future_state'),'future_state');
    await task.ack({...w,state:'failed',notification:{state:'unknown'}});
    assert.match(dialogs.at(-1).message,/通知/);
    assert.doesNotMatch(dialogs.at(-1).message,/停止后续/);
    await task.ack(w);
    assert.match(dialogs.at(-1).message,/请先确认原执行节点已隔离/);
    assert.match(dialogs.at(-1).message,/停止后续调度/);
    assert.ok(dialogs.at(-1).details.includes('core-b · 选主版本 3 · 执行记录版本 7'));
    assert.deepEqual(calls.at(-2).data,{id:w.id,version:7,scheduled_at:w.scheduled_at,action:'ack',isolation_confirmed:true});
    assert.equal(calls.at(-1).method,'GET');

    const claimed = {...w, state:'claimed', outcome:'not_sent'};
    assert.equal(task.canCancel(claimed),true);
    for(const patch of [{epoch:5},{state:'submitted'},{outcome:'unknown'},{definition_version:1},{scheduled_at:2}]) {
        assert.equal(task.canCancel({...claimed,...patch}),false);
    }
    await task.cancelClaim(claimed);
    assert.match(dialogs.at(-1).title,/停止后续调度/);
    assert.ok(dialogs.at(-1).details.includes('core-b · 选主版本 3'));
    assert.deepEqual(calls.at(-2).data,{id:w.id,version:19,action:'cancel'});

    // 用户确认期间已切到别的集群，禁止把旧操作发到新目标。
    const request = task.ack(w);
    task.product='next';
    task.$onChanges();
    const writes = () => calls.filter(c=>c.method==='PUT');
    await request;
    await flush();
    assert.equal(writes().length,3);
    task.$onDestroy();

    const ha={product:'orders'};
    controllers.leadershipPage.call(ha,api,confirm,{},interval,Promise,scope);
    ha.$onChanges();
    await flush();
    assert.equal(ha.summary(),'Master 就绪');
    ha.v={...overview,leader_ready:false,leader:{...overview.leader,phase:'degraded'}};
    assert.equal(ha.summary(),'部分资源受限');
    ha.v.draining=true;
    assert.equal(ha.summary(),'正在排空');
    ha.v=overview;
    assert.equal(ha.reason('capacity_relocation'),'迁出 Master 以腾出接管容量');
    assert.equal(ha.reason('step_down'),'手动切换 Master');
    assert.equal(ha.reason('lease_deadline'),'续租超时');
    assert.equal(ha.reason('kv_deadline'),'Master 身份校验超时');
    assert.equal(ha.reason('primary_still_linked'),'副本仍连接原主库');
    assert.equal(ha.reason('replica_too_old'),'副本与主库断开时间超过上限');
    assert.equal(ha.reason('ownership_changed'),'本节点已停止担任 Master');
    assert.equal(ha.reason('worker_and_destination_unverified'),'尚未确认迁移进程状态和目标端写入结果');
    assert.equal(ha.reason('future_code'),'future_code');
    assert.equal(ha.phase('OldPrimaryFenced'),'原主库已隔离');
    assert.equal(ha.action('task/ack'),'归档执行记录');
    assert.equal(ha.action('task/replace'),'更新任务计划');
    assert.equal(ha.action('group/create'),'新建空分组');
    assert.equal(ha.action('future/action'),'future/action');
    await ha.switchMaster();
    assert.deepEqual(dialogs.at(-1).details,['当前 Master core-a','选主版本 5']);
    await flush();
    assert.deepEqual(writes().at(-1).data,{expected_epoch:5,confirm:true});
    assert.ok(writes().at(-1).path.includes('leadership/step-down'));
    confirm.open=()=>Promise.reject(new Error('canceled'));
    await ha.switchMaster();
    assert.equal(writes().length,4);
    ha.recovery={operations:{entries:{op:{id:'op',origin_node:'core-b',epoch:3,version:1}}}};
    confirm.open=d=>{dialogs.push(d);return Promise.reject(new Error('canceled'));};
    ha.ack({id:'op'});
    await flush();
    assert.match(dialogs.at(-1).message,/请先确认原执行节点已隔离/);
    assert.match(dialogs.at(-1).message,/不会解除维护锁/);
    assert.equal(writes().length,4);
    api.role=()=>'reader';
    ha.$onChanges();
    await flush();
    assert.equal(ha.admin,false);
    assert.equal(ha.tasks,false);
    assert.equal(ha.canSwitch(),false);
    assert.deepEqual(ha.features,[]);
    assert.equal(ha.feature({name:'shared_tasks',stage:'experimental',intent:'true',check:'required',supported:true}).check,'待核对');
    assert.equal(ha.feature({name:'shared_tasks',stage:'experimental',intent:'true',check:'future',supported:true}).check,'未知');
    assert.equal(ha.rows.length,0); // 旧响应不得虚构持续时间。
    assert.equal(ha.present({type:'takeover',status:'future',reason:'new_code'}).state,'未知');
    assert.match(ha.present({type:'takeover',status:'future',reason:'new_code'}).advice,/new_code/);
    assert.match(apiService.errorMessage({data:{error:'revision_unavailable'}}),/所需版本/);
    api.role=()=>'admin';
    let finish;
    api.request=()=>new Promise(resolve=>{finish=resolve;});
    const late=ha.load();
    ha.product='new';
    const fresh={...overview,cluster_name:'new',cluster_id:'different',generation:2,
        conditions:[{cluster_id:'id',generation:1,type:'takeover',epoch:5,status:'true'},
            {cluster_id:'different',generation:2,type:'master',epoch:5,status:'true'},
            {cluster_id:'different',generation:2,type:'takeover',epoch:5,status:'future'}]};
    api.request=()=>Promise.resolve(fresh);
    ha.$onChanges();
    await flush();
    finish(overview);
    await late;
    assert.equal(ha.v.cluster_id,'different');
    assert.equal(ha.rows.length,2);
    assert.equal(ha.summary(),'接管状态未知');
    assert.equal(ha.canSwitch(),false);
    api.role=()=>null;
    ha.load();
    assert.equal(ha.v,null);
    assert.deepEqual(ha.rows,[]);
    assert.equal(ha.audit,null);
    assert.equal(ha.recovery,null);
    ha.$onDestroy();
}
check().catch(e=>{console.error(e);process.exitCode=1;});

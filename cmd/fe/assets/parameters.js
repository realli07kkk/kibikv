'use strict';

dashboard.component('parametersPage',{
    bindings:{product:'<'},
    template:`
    <div class="diag-stack">
        <page-header title="参数管理" description="核对启动值、运行值和下发目标。参数组保存在协调器。Valkey 在线参数可单独选择重写配置文件。"></page-header>
        <header class="card card-header">
            <div><h2 class="card-title">当前版本 #{{$ctrl.view.revision || 0}}</h2>
                <p ng-if="$ctrl.view">Proxy 已确认 {{$ctrl.ready}} / {{$ctrl.proxies.length}} 台 · 节点间有差异的参数 {{$ctrl.view.inconsistent.length || 0}} 项</p>
            </div>
            <div class="card-actions">
                <button class="button button-secondary" ng-click="$ctrl.load()" ng-disabled="$ctrl.busy || $ctrl.draft">刷新参数</button>
                <button class="button button-secondary" ng-if="$ctrl.admin" ng-click="$ctrl.publish('重新下发', {retry:true})"
                    ng-disabled="$ctrl.busy || $ctrl.draft || !$ctrl.view.revision">重新下发</button>
                <button class="button button-primary" ng-if="$ctrl.admin" ng-disabled="$ctrl.busy || $ctrl.draft || !$ctrl.view" ng-click="$ctrl.edit()">新增参数组</button>
            </div>
        </header>
        <p class="inline-alert inline-alert--error" role="alert" ng-if="$ctrl.error">{{$ctrl.error}}</p>
        <p class="inline-alert inline-alert--warning" role="status" ng-if="$ctrl.view && $ctrl.ready!==$ctrl.proxies.length">
            部分 Proxy 尚未确认。请核对节点版本和状态后重发。未响应的节点不参与一致性比较。</p>
        <loading-skeleton ng-if="$ctrl.busy && !$ctrl.view"></loading-skeleton>
        <section class="card diag-stack" ng-if="$ctrl.draft">
            <header class="card-header">
                <div><h2 class="card-title">{{$ctrl.draft.template?'参数模板':'发布参数组'}}</h2>
                    <p>模板保存选中参数。从模板创建参数组后才会应用。取消选择或移除参数组将恢复对应的启动值。</p></div>
            </header>
            <form name="editor" class="diag-stack" ng-submit="editor.$valid && $ctrl.save()">
                <div class="diag-controls">
                    <label class="form-label">名称<input class="form-control" required maxlength="96" ng-disabled="$ctrl.editing" ng-model="$ctrl.draft.id" placeholder="字母、数字、点、冒号、下划线和连字符"></label>
                    <label class="form-label">应用组件<select class="form-control" ng-disabled="$ctrl.editing" ng-model="$ctrl.draft.component" ng-change="$ctrl.reset()">
                        <option value="proxy">Proxy</option><option value="dashboard">Dashboard</option>
                    </select></label>
                    <label><input type="checkbox" ng-model="$ctrl.draft.template" ng-disabled="$ctrl.editing"> 仅保存为模板</label>
                    <label class="form-label" ng-if="!$ctrl.draft.template && $ctrl.draft.component==='proxy'">应用范围
                        <select class="form-control" ng-model="$ctrl.scope"><option value="some">指定节点</option><option value="all">所有节点（含后续新增）</option></select>
                    </label>
                </div>
                <div class="diag-controls" ng-if="!$ctrl.draft.template && $ctrl.draft.component==='proxy' && $ctrl.scope==='some'">
                    <label ng-repeat="p in $ctrl.proxies"><input type="checkbox" ng-model="$ctrl.selected[p.token]"> {{p.address}}</label>
                </div>
                <div class="diag-scroll">
                    <table class="diag-table" aria-label="在线参数编辑"><thead><tr><th>覆盖项</th><th>取值</th><th>默认 / 范围</th><th>说明</th></tr></thead>
                        <tbody><tr ng-repeat="d in $ctrl.editable">
                            <td><label><input type="checkbox" ng-model="$ctrl.enabled[d.name]"> {{d.name}}</label></td>
                            <td><input class="form-control" type="number" ng-attr-aria-label="{{d.name}} 参数值" ng-disabled="!$ctrl.enabled[d.name]"
                                ng-model="$ctrl.values[d.name]" ng-required="$ctrl.enabled[d.name]" min="{{d.min}}" max="{{d.max}}" step="1"></td>
                            <td>{{d.default}} / {{d.min}} 至 {{d.max}} {{d.unit}}</td><td>{{d.description}}</td>
                        </tr></tbody>
                    </table>
                </div>
                <div class="diag-controls"><button class="button button-primary" ng-disabled="$ctrl.busy || editor.$invalid">预览配置差异</button>
                    <button class="button button-secondary" type="button" ng-click="$ctrl.draft=null; $ctrl.error=''" ng-disabled="$ctrl.busy">取消编辑</button>
                </div>
            </form>
        </section>
        <change-record ng-if="$ctrl.view && !$ctrl.draft" kind="parameters" product="$ctrl.product" source="$ctrl.view" identity="$ctrl.view.revision"></change-record>
        <div class="tabs" ng-if="$ctrl.view && !$ctrl.draft" role="tablist" aria-label="参数管理视图">
            <button ng-repeat="t in $ctrl.tabs" type="button" role="tab" class="tab-button" ng-class="{active:$ctrl.tab===t}"
                ng-attr-aria-selected="{{$ctrl.tab===t}}" ng-click="$ctrl.tab=t">{{t}}</button>
        </div>
        <function-libraries ng-if="$ctrl.view && !$ctrl.draft && $ctrl.tab==='函数库'" product="$ctrl.product"></function-libraries>
        <valkey-parameters ng-if="$ctrl.view && !$ctrl.draft && $ctrl.tab==='Valkey 在线参数'" product="$ctrl.product"></valkey-parameters>
        <section class="card diag-stack" ng-if="$ctrl.view && !$ctrl.draft && $ctrl.tab==='运行参数'">
            <div class="diag-controls">
                <label class="form-label">组件<select aria-label="组件" class="form-control" ng-model="$ctrl.kind" ng-change="$ctrl.switch()">
                    <option value="proxy">Proxy</option><option value="dashboard">Dashboard</option><option value="valkey">Valkey</option>
                </select></label>
                <label class="form-label">分类<select class="form-control" ng-model="$ctrl.category" ng-change="$ctrl.filter()" ng-options="k for k in $ctrl.categories"><option value="">全部分类</option></select></label>
                <label class="form-label">搜索参数<input type="search" class="form-control" placeholder="名称或说明" ng-model="$ctrl.query" ng-change="$ctrl.filter()"></label>
                <label ng-if="$ctrl.kind==='proxy'"><input type="checkbox" ng-model="$ctrl.only" ng-change="$ctrl.filter()"> 仅显示差异</label>
            </div>
            <p class="form-hint" ng-if="$ctrl.kind==='valkey'">这里是已有的 INFO 样本。实时查询、灰度修改和回滚请打开「Valkey 在线参数」。</p>
            <p class="form-hint" ng-if="$ctrl.kind==='proxy'">运行值按新连接读取。已有会话保留原值。灰度发布可能产生预期内差异。</p>
            <div class="diag-outcomes"><span ng-repeat="n in $ctrl.nodes">{{n.address}} · {{$ctrl.status[n.status] || n.status}} {{n.component==='valkey'?'':'#'+n.revision}}</span></div>
            <div class="diag-scroll">
                <table class="diag-table" aria-label="参数目录">
                    <thead><tr><th>名称 / 分类</th><th>默认值</th><th>运行值</th><th>生效方式</th><th>说明</th></tr></thead>
                    <tbody ng-repeat="d in $ctrl.rows track by d.name">
                        <tr><td><button class="button button-secondary" ng-click="d.open=!d.open" ng-attr-aria-expanded="{{!!d.open}}">{{d.name}}</button>
                            <br>{{d.category}} <strong ng-if="d.diff">· 有差异</strong></td>
                            <td>{{d.default || '—'}} {{d.unit}}</td><td>{{d.actual}}</td><td>{{$ctrl.modes[d.activation]}}</td>
                            <td style="white-space:normal;min-width:18ch">{{d.description}}</td></tr>
                        <tr ng-if="d.open"><td colspan="5"><table class="diag-table" aria-label="逐节点参数">
                            <thead><tr><th>节点</th><th>启动值</th><th>运行值</th><th>目标值</th><th>同步</th></tr></thead>
                            <tbody><tr ng-repeat="n in $ctrl.nodes"><td>{{n.address}}</td><td>{{n.startup[d.name] || '—'}}</td><td>{{n.current[d.name] || '—'}}</td>
                                <td>{{n.target[d.name] || '—'}}</td><td>{{n.drift && n.drift.includes(d.name)?'未达目标':$ctrl.status[n.status]}}</td></tr></tbody>
                        </table></td></tr>
                    </tbody>
                </table>
                <p ng-if="!$ctrl.rows.length">没有符合条件的参数。</p>
            </div>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view && !$ctrl.draft && $ctrl.tab==='参数组与模板'">
            <p class="form-hint">同一参数在同一节点只能由一个参数组覆盖。模板不会自动应用，修改模板不影响已创建的参数组。</p>
            <div class="diag-controls" ng-repeat="r in $ctrl.view.rules track by r.id">
                <div><strong>{{r.id}} · {{r.template?'模板':'已发布'}} · {{$ctrl.range(r)}}</strong>
                    <div ng-repeat="(name,val) in r.values"><code>{{name}}</code>　{{val}}</div>
                </div>
                <button class="button button-secondary" ng-if="$ctrl.admin && r.template" ng-disabled="$ctrl.busy" ng-click="$ctrl.edit(r,true)">使用模板</button>
                <button class="button button-secondary" ng-if="$ctrl.admin" ng-disabled="$ctrl.busy" ng-click="$ctrl.edit(r)">编辑</button>
                <button class="button button-secondary" ng-if="$ctrl.admin" ng-disabled="$ctrl.busy" ng-click="$ctrl.remove(r)">移除</button>
            </div>
            <p class="form-hint" ng-if="!$ctrl.view.rules.length">尚无在线参数组，沿用启动设置。</p>
        </section>
        <section class="card diag-stack" ng-if="$ctrl.view && !$ctrl.draft && $ctrl.tab==='配置历史'">
            <div class="diag-controls">
                <label class="form-label">基准版本<select class="form-control" ng-model="$ctrl.prev" ng-change="$ctrl.compare()" ng-options="v as $ctrl.when(v) for v in $ctrl.versions"></select></label>
                <label class="form-label">比较版本<select class="form-control" ng-model="$ctrl.next" ng-change="$ctrl.compare()" ng-options="v as $ctrl.when(v) for v in $ctrl.versions"></select></label>
                <button class="button button-danger" ng-if="$ctrl.admin" ng-disabled="$ctrl.busy || $ctrl.prev.revision===$ctrl.view.revision" ng-click="$ctrl.rollback()">回滚到基准版本</button>
            </div>
            <p class="form-hint">回滚会重发基准版本中的所有参数组和模板，确认前会对比当前版本。回滚本身生成一条新版本。</p>
            <div class="diag-scroll"><table class="diag-table" aria-label="参数版本差异">
                <thead><tr><th>名称 / 参数</th><th>基准版本</th><th>比较版本</th></tr></thead>
                <tbody><tr ng-repeat="r in $ctrl.changes"><td>{{r.name}}</td><td>{{r.before}}</td><td>{{r.after}}</td></tr></tbody>
            </table></div>
            <span ng-if="!$ctrl.changes.length">两个版本配置相同。</span>
        </section>
    </div>`,
    controller:['Api','Confirm','$scope',function(Api,Confirm,scope){
        const c=this, path='/api/topom/parameters/{xauth}';
        let epoch=0;
        c.tabs=['运行参数','参数组与模板','配置历史','Valkey 在线参数','函数库'];
        c.status={ready:'已确认',conflict:'版本冲突',behind:'版本落后',unconfirmed:'未响应',unsupported:'未支持',missing:'未采集',stale:'采集过期'};
        c.modes={new_session:'新连接',new_batch:'下一批次',restart:'修改后重启',managed:'独立管理',readonly:'只读'};
        c.when=v=>'#'+v.revision+' · '+(v.updated_at?new Date(v.updated_at*1000).toLocaleString():'初始配置');
        c.range=r=>{
            if (r.template) return r.component;
            if (r.component==='dashboard') return 'Dashboard';
            return r.targets?.length?r.targets.map(t=>c.proxies.find(p=>p.token===t)?.address||t).join('、'):'全部 Proxy';
        };
        const flatten=rules=>{
            const m=new Map();
            for (const r of rules) {
                m.set(r.id+' · 范围',(r.template?'模板 · ':'')+c.range(r));
                for (const [name,value] of Object.entries(r.values)) m.set(r.id+' · '+name,String(value));
            }
            return m;
        };
        function diff(left,right){
            const a=flatten(left), b=flatten(right);
            return [...new Set([...a.keys(),...b.keys()])].sort().filter(k=>a.get(k)!==b.get(k))
                .map(name=>({name,before:a.get(name)??'无覆盖',after:b.get(name)??'无覆盖'}));
        }
        c.compare=()=>{ c.changes=diff(c.prev.rules,c.next.rules); };
        c.switch=()=>{
            c.nodes=c.view.nodes.filter(n=>n.component===c.kind);
            c.catalog=c.view.definitions.filter(d=>d.component===c.kind).map(d=>{
                const vals=[...new Set(c.nodes.map(n=>n.current?.[d.name]).filter(x=>x!=null))];
                const actual=vals.length>1?vals.length+' 种取值':vals[0]??'—';
                return {...d,actual,diff:vals.length>1||c.nodes.some(n=>n.drift?.includes(d.name))};
            });
            c.categories=[...new Set(c.catalog.map(d=>d.category))];
            c.category=c.query='';
            c.only=false;
            c.filter();
        };
        c.filter=()=>{
            const s=(c.query||'').trim().toLowerCase();
            c.rows=c.catalog.filter(d=>(!c.only || d.diff)&&(!c.category||d.category===c.category)
                &&(d.name+' '+d.description).toLowerCase().includes(s));
        };
        c.load=body=>{
            const id=++epoch;
            c.busy=true;
            c.error='';
            return Api.request(body?'PUT':'GET',c.product,path,body).then(v=>{
                if(id!==epoch)return;
                c.view=v;
                c.draft=null;
                c.proxies=v.nodes.filter(n=>n.component==='proxy');
                c.ready=c.proxies.filter(p=>p.status==='ready').length;
                c.versions=[{revision:v.revision,updated_at:v.updated_at,rules:v.rules},...(v.history||[])];
                c.prev=c.versions[1]||c.versions[0];
                c.next=c.versions[0];
                c.compare();
                c.switch();
            }).catch(e=>{ if(id===epoch)c.error=Api.errorMessage(e)+'。请刷新参数后核对版本。'; })
                .finally(()=>{ if(id===epoch)c.busy=false; });
        };
        c.edit=(r,apply)=>{
            c.error='';
            c.editing=!!r && !apply;
            c.draft=r?angular.copy(r):{id:'',component:c.kind==='dashboard'?'dashboard':'proxy',template:false};
            if (apply) {c.draft.id='';c.draft.template=false;}
            c.reset(r);
        };
        c.reset=r=>{
            c.editable=c.view.definitions.filter(d=>d.component===c.draft.component && ['new_batch','new_session'].includes(d.activation));
            c.enabled=Object.fromEntries(Object.keys(r?.values||{}).map(k=>[k,true]));
            c.values=Object.fromEntries(c.editable.map(d=>[d.name,r?.values[d.name]??Number(d.default)]));
            c.selected=Object.fromEntries((r?.targets||[]).map(t=>[t,true]));
            c.scope=c.editing && !r?.targets?.length?'all':'some';
        };
        c.save=()=>{
            const r={id:c.draft.id,template:!!c.draft.template,component:c.draft.component,values:{},targets:[]};
            if (!/^[A-Za-z0-9_.:-]{1,96}$/.test(r.id)) { c.error='参数组名称无效。'; return; }
            if (!c.editing && c.view.rules.some(x=>x.id===r.id)) {c.error='名称已存在。';return;}
            for (const name of Object.keys(c.enabled)) if(c.enabled[name])r.values[name]=c.values[name];
            if (!Object.keys(r.values).length) {c.error='请勾选需要覆盖的参数。';return;}
            if (!r.template && r.component==='proxy' && c.scope==='some') {
                r.targets=c.proxies.filter(n=>c.selected[n.token]).map(n=>n.token);
                if (!r.targets.length){ c.error='请指定节点，或明确选择全部节点。'; return; }
            }
            const rules=c.editing?c.view.rules.map(v=>v.id===r.id?r:v):[...c.view.rules,r];
            return c.publish(r.template?'保存模板':'发布参数组',{rules},rules);
        };
        c.remove=r=>{
            const rules=c.view.rules.filter(x=>x!==r);
            return c.publish('移除 '+r.id,{rules},rules);
        };
        c.rollback=()=>c.publish('回滚到 #'+c.prev.revision,{rollback:c.prev.revision},c.prev.rules);
        c.publish=(title,body,next)=>{
            if(!c.admin||c.busy)return;
            const id=epoch;
            const changes=next?diff(c.view.rules,next):[];
            if (next&&!changes.length){c.error='配置没有变化。';return;}
            c.busy=true;
            const details=next?changes.map(t=>t.name+'　'+t.before+' → '+t.after):'向所有已登记 Proxy 重新同步当前版本。';
            const record={kind:'parameters',product:c.product,source:{revision:c.view.revision,rules:c.view.rules,nodes:c.view.nodes,
                inconsistent:c.view.inconsistent,changes:changes.length,next:next?.length,resync:!next}};
            return Confirm.open({title:title+'？',record,message:'当前版本 #'+c.view.revision+'。连接参数仅用于新连接，slot 迁移参数在新批次生效。移除覆盖会恢复启动值。',details,confirmText:'确认变更',danger:true})
                .then(()=>{if(id!==epoch)return; c.tab=c.tabs[1]; return c.load({...body,expected_revision:c.view.revision});},
                    ()=>{if(id===epoch)c.busy=false;});
        };
        c.$onChanges=()=>{
            c.admin=Api.role(c.product)==='admin';
            c.kind='proxy'; c.tab=c.tabs[0]; c.draft=c.view=null;
            c.load();
        };
        c.$onDestroy=()=>{epoch++;};
        scope.$on('cluster:refreshRequested',(e,v)=>{ if(v?.product===c.product&&!c.draft&&!c.busy)c.load(); });
    }]
});

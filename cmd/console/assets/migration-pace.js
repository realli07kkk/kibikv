'use strict';

consoleApp.component('migrationPace',{
    bindings:{product:'<'},
    template:`
    <section class="card diag-stack" aria-label="slot 迁移调速策略">
        <header class="card-header">
            <div><h2 class="card-title">slot 迁移调速 · #{{$ctrl.view.revision || 0}}</h2>
                <p>策略覆盖整个 slot 迁移队列。手工暂停优先，策略只会收紧手工间隔与并发上限。已发出的批次允许完成。</p>
            </div>
            <div class="card-actions">
                <button class="button button-secondary" ng-disabled="$ctrl.busy||$ctrl.draft" ng-click="$ctrl.load()">刷新状态</button>
                <button class="button button-primary" ng-if="$ctrl.editable" ng-disabled="!$ctrl.view||$ctrl.busy||$ctrl.draft" ng-click="$ctrl.edit()">编辑策略</button>
            </div>
        </header>
        <p class="inline-alert inline-alert--error" ng-if="$ctrl.error" role="alert">{{$ctrl.error}}</p>
        <div class="diag-outcomes" ng-if="$ctrl.view">
            <span>模式 <b>{{$ctrl.modes[$ctrl.view.config.mode]}}</b></span>
            <span>当前 <b>{{$ctrl.view.effective_pause?'暂停':'可执行'}} · {{$ctrl.reason($ctrl.view.effective_reason)}}</b></span>
            <span>批次间隔 <b>{{$ctrl.view.effective_delay_us}} μs</b></span><span>最大并发 <b>{{$ctrl.view.effective_parallel}}</b></span>
            <span ng-if="$ctrl.view.sample.at">样本覆盖 <b>{{$ctrl.view.sample.coverage}} / {{$ctrl.view.sample.proxies}}</b></span>
            <span ng-if="$ctrl.view.sample.coverage">最高 P99 <b>{{$ctrl.view.sample.p99_us}} μs</b> · 后端错误 <b>{{$ctrl.view.sample.error_percent | number:2}}%</b></span>
        </div>
        <p class="form-hint" ng-if="$ctrl.view.config.mode==='observe'">模拟建议 · {{$ctrl.reason($ctrl.view.reason)}} · {{$ctrl.view.paused?'暂停':$ctrl.view.delay_us+' μs，并发 '+$ctrl.view.parallel}}</p>
        <form ng-if="$ctrl.draft" name="edit" class="diag-stack" ng-submit="edit.$valid && $ctrl.save()">
            <div class="diag-controls">
                <label class="form-label">运行模式<select class="form-control" aria-label="调速模式" ng-model="$ctrl.draft.mode" ng-options="k as v for (k,v) in $ctrl.modes"></select></label>
                <label ng-if="$ctrl.draft.mode!=='off'" class="form-label">并发上限<input type="number" class="form-control" ng-model="$ctrl.draft.parallel" min="1" max="1024" required></label>
            </div>
            <div ng-if="$ctrl.draft.mode!=='off'" class="diag-controls">
                <label class="form-label">开始时间<input class="form-control" ng-model="$ctrl.start" placeholder="00:00" maxlength="5" required></label>
                <label class="form-label">结束时间<input class="form-control" ng-model="$ctrl.end" placeholder="00:00" maxlength="5" required></label>
                <label class="form-label">UTC 偏移分钟<input class="form-control" type="number" min="-840" max="840" ng-model="$ctrl.draft.utc_offset_minutes" required></label>
                <label class="form-label">最小间隔 μs<input class="form-control" type="number" min="0" max="1000000" ng-model="$ctrl.draft.min_us" required></label>
                <label class="form-label">最大间隔 μs<input class="form-control" type="number" min="0" max="1000000" ng-model="$ctrl.draft.max_us" required></label>
            </div>
            <p class="form-hint" ng-if="$ctrl.draft.mode!=='off'">时间按 HH:mm 填写，允许跨午夜。起止相同时全天执行。固定模式使用最小间隔。北京时间偏移为 480。</p>
            <div class="diag-controls" ng-if="['adaptive','observe'].includes($ctrl.draft.mode)">
                <label class="form-label">减速 P99 μs<input class="form-control" type="number" min="1" max="60000000" ng-model="$ctrl.draft.slow_p99_us" required></label>
                <label class="form-label">暂停 P99 μs<input class="form-control" type="number" min="1" max="60000000" ng-model="$ctrl.draft.pause_p99_us" required></label>
                <label class="form-label">暂停错误率 (%)<input class="form-control" type="number" min="1" max="100" ng-model="$ctrl.draft.pause_error_percent" required></label>
                <label class="form-label">每台最低样本数<input class="form-control" type="number" min="1" max="1000000" ng-model="$ctrl.draft.min_samples" required></label>
            </div>
            <p class="form-hint" ng-if="['adaptive','observe'].includes($ctrl.draft.mode)">使用已开启的 Proxy 延迟采样。覆盖不足或指标过期时自适应模式暂停 slot 迁移，连续三轮正常后恢复。</p>
            <div class="diag-controls">
                <button class="button button-secondary" type="button" ng-click="$ctrl.draft=null" ng-disabled="$ctrl.busy">放弃</button>
                <button class="button button-primary" ng-disabled="$ctrl.busy||edit.$invalid">预览策略</button>
            </div>
        </form>
        <details ng-if="$ctrl.view.history.length"><summary>历史版本与回滚</summary>
            <div class="diag-controls" ng-repeat="h in $ctrl.view.history">
                <span>#{{h.revision}} · {{$ctrl.modes[h.rules.mode]||'初始配置'}}</span>
                <button class="button button-secondary" ng-if="$ctrl.editable" ng-disabled="$ctrl.busy||$ctrl.draft" ng-click="$ctrl.change({rollback:h.revision})">回滚到 #{{h.revision}}</button>
            </div>
        </details>
    </section>`,
    controller:['Api','Confirm','$interval',function(Api,Confirm,$interval){
        const c=this;
        let version=0;
        const pad=i=>String(i).padStart(2,'0');
        const clock=i=>pad(Math.floor(i/60))+':'+pad(i%60);
        const parse=x=>/^([01]\d|2[0-3]):[0-5]\d$/.test(x)?60*Number(x.slice(0,2))+Number(x.slice(3)):null;
        c.modes={off:'关闭',observe:'观察',fixed:'固定窗口',adaptive:'自适应'};
        c.reason=x=>({manual:'手工暂停',warming:'等待采样',window:'不在执行窗口',stale:'样本过期',coverage:'采集节点不完整',
            samples:'样本数不足',dropped:'采样有丢弃',slow:'延迟偏高',latency:'延迟超限',errors:'后端错误超限',
            unconfirmed:'写入未确认',normal:'正常',recovering:'恢复观察中'}[x]||c.modes[x]||x);
        c.load=body=>{
            const id=++version;c.busy=true;c.error='';
            const path=body?'slots':'monitor';
            return Api.request(body?'PUT':'GET',c.product,'/api/topom/'+path+'/migration-pace/{xauth}',body).then(v=>{
                if(id!==version)return;
                c.view=v;c.draft=null;
            }).catch(e=>{if(id===version)c.error=Api.errorMessage(e);}).finally(()=>{if(id===version)c.busy=false;});
        };
        c.edit=()=>{c.draft=angular.copy(c.view.config);c.start=clock(c.draft.start_minute);c.end=clock(c.draft.end_minute);};
        c.save=()=>{
            const config={...c.draft,start_minute:parse(c.start),end_minute:parse(c.end)};
            if(config.start_minute==null||config.end_minute==null){c.error='请按 HH:mm 填写时间。';return;}
            if(config.mode!=='off'&&config.max_us<config.min_us){c.error='最大间隔须大于或等于最小间隔。';return;}
            if(['observe','adaptive'].includes(config.mode)&&(!config.max_us||config.slow_p99_us>=config.pause_p99_us)){c.error='请设置正的最大间隔，暂停阈值需高于减速阈值。';return;}
            return c.change({config});
        };
        c.change=data=>{
            const id=version;c.busy=true;
            return Confirm.open({title:'更新 slot 迁移调速策略？',message:'将影响全队列。自动控制不会解除手工暂停。',details:data,danger:true,confirmText:'确认更新'})
                .then(()=>{if(id===version)return c.load({...data,expected_revision:c.view.revision});},()=>{if(id===version)c.busy=false;});
        };
        c.$onChanges=()=>{c.editable=['admin','dba'].includes(Api.role(c.product));c.view=c.draft=null;c.load();};
        const timer=$interval(()=>{if(!c.busy&&!c.draft)c.load();},5000);
        c.$onDestroy=()=>{version++;$interval.cancel(timer);};
    }]
});

'use strict';

// 只传递已选中的子页名。文档链接由公开站点根地址和固定主题拼成，不携带集群或管理身份。
consoleApp.directive('helpTopic', function () {
    return {link(scope, element, attrs) {
        attrs.$observe('helpTopic', value => scope.$emit('guide:topic', value));
    }};
});

consoleApp.factory('Guides', function () {
    const topics = {
        overview: ['集群总览', 'console/', '先确认集群名、最后刷新时间和节点覆盖，再从异常项打开资源详情。'],
        'overview.history': ['历史监控', 'monitoring/history/', '选择同一批资源和时间窗口。采样中断或进程更换可能导致速率缺测。'],
        'overview.alerts': ['告警处置', 'monitoring/alerts/', '核实最近有效样本和故障时段。认领停止重复提醒，缺测不会自动恢复。'],
        'overview.monitor': ['监控链路', 'monitoring/coverage/', '核对各节点样本、采集周期和最近投递结果。外部接收端要单独检查。'],
        proxies: ['Proxy 上下线', 'operations/proxies/', '应用连接业务端口。新增入口先验证实际路由与读写，将旧 Proxy 从流量入口移除后再处理旧进程。'],
        groups: ['复制与主库切换', 'operations/groups/', '检查每个副本的上游、复制历史和延迟。提升前确认原主库已隔离。'],
        slots: ['slot 归属与迁移', 'operations/slots/', '检查 1024 个 slot 的归属、动作和 slot 锁。迁移计划变化后重新预览。'],
        sentinels: ['Sentinel 选举', 'operations/ha/', '发生冲突时先比对Sentinel 配置版本（config-epoch）、节点实际角色和各 Proxy 路由，暂停拓扑变更。'],
        security: ['访问控制', 'operations/acl/', '核对受管账号、绑定 DB 和各代理的实际生效修订，再做授权与拒绝测试。'],
        'security.qps': ['Proxy 限流', 'operations/proxy-qps/', '上限按单个入口执行。先看流量分布和各 Proxy 的确认结果。'],
        'security.policies': ['治理策略', 'operations/policies/', '先在少量入口观察规则匹配，再检查拒绝和回滚版本。'],
        'security.auth-guard': ['登录保护', 'operations/auth-guard/', '锁定按入口和来源分别统计。先排除错误凭据重试，再决定是否解锁。'],
        'security.audit': ['审计日志', 'security/audit/', '先看丢弃、队列和存储状态。导出前确认检索范围并保护文件。'],
        'security.tls': ['证书与轮换', 'security/tls/', '区分监听端与外连证书。轮换前先检查信任链和双方握手。'],
        diagnostics: ['请求延迟', 'monitoring/latency/', '对齐采样窗口，比较排队、后端往返与写回。分阶段 P99 不能相加。'],
        'diagnostics.engine': ['内核诊断', 'monitoring/latency/', '内核执行耗时不含网络往返。核对节点角色和采集开关。'],
        'diagnostics.traffic': ['热点与流量', 'monitoring/traffic/', '按 DB 和本轮指纹对照热点与 slot 负载，核对采样率。'],
        'diagnostics.cache': ['限时热键缓存', 'operations/hot-key-cache/', '只选择允许短时旧值的读取。复核命中、内存和失效广播。'],
        'diagnostics.sessions': ['客户端会话', 'monitoring/sessions/', '按来源和连接数定位突增。断开前确认影响和重连压力。'],
        'diagnostics.logs': ['慢日志与大请求', 'monitoring/server-logs/', '核对采集节点和截断情况，区别慢命令和大响应。'],
        'diagnostics.trace': ['条件追踪', 'monitoring/trace/', '缩小匹配范围和时长，检查丢弃与窗口差异。'],
        'diagnostics.report': ['健康诊断与脱敏导出', 'monitoring/health/', '先看样本覆盖和省略数，信息不足时不要直接切换主库。'],
        parameters: ['参数管理', 'operations/parameters/', '比较目标与实际值，先灰度变更并保留可回退版本。'],
        leadership: ['Core 高可用', 'operations/managed-core/', '核对当前 Master、接管限制和共享任务。切换前先确认节点和选主版本。'],
        tasks: ['运维任务', 'operations/tasks/', '确认执行时间、互斥条件和任务阶段。结果未知时先核对现场。'],
        analysis: ['RDB 数据分析', 'operations/rdb/', '注意快照生成时间和来源，多个文件可能来自不同时间点。'],
        'analysis.backup': ['备份与隔离恢复', 'operations/backup/', '核对快照生成时间、覆盖组数和读回校验。隔离恢复使用独立的空集群。'],
        recovery: ['PITR 数据闪回', 'operations/pitr/', '只恢复同机单个主库。截断后必须检查加载、副本和业务样本，再解除维护。'],
        migration: ['数据迁移与切换', 'migration/cutover/', '先确认源端停写和逐分片确认位置，任务结束后重新校验并抽查业务。']
    };
    function url(base, path) {
        if (!base || !/^https?:\/\//.test(base)) return '';
        try {
            const root = new URL(base);
            if (root.username || root.password || root.search || root.hash) return '';
            return root.href.replace(/\/+$/, '') + '/docs/' + path;
        } catch (_) { return ''; }
    }
    return {
        topic(page, tab) { return topics[page + '.' + tab] || topics[page] || topics.overview; },
        url
    };
});

'use strict';

consoleApp.component('appShell', {
    template: `
        <div class="app-frame" ng-class="{'sidebar-is-collapsed': $ctrl.collapsed}" ng-cloak>
            <header class="topbar">
                <button class="brand" type="button" ng-click="$ctrl.goHome()" aria-label="KibiKV Console 总览">
                    <img class="brand-mark" src="brand/icon.svg" width="34" height="34" alt="">
                    <span class="brand-copy"><img src="brand/wordmark.svg" width="78" height="24" alt="KibiKV"><small>Console</small></span>
                </button>
                <nav class="top-navigation" aria-label="主要业务模块">
                    <button type="button" ng-repeat="item in $ctrl.topNavigation" ng-if="$ctrl.topVisible(item)" aria-label="{{item.label}}"
                        ng-class="{active: $ctrl.isTopActive(item)}"
                        ng-click="$ctrl.openTop(item)" ng-disabled="!$ctrl.route.product">
                        <ui-icon name="{{item.icon}}" size="17"></ui-icon>
                        <span>{{item.label}}</span>
                    </button>
                </nav>
                <div class="topbar-actions">
                    <button type="button" class="environment-badge" ng-if="$ctrl.mock" ng-click="$ctrl.scenariosOpen=true"
                        aria-label="选择 Mock 演练场景" title="选择演练场景"><span></span> Mock <span class="mock-label">演练</span></button>
                    <button class="icon-button" type="button" ng-click="$ctrl.refresh()" ng-disabled="!$ctrl.route.product"
                        aria-label="刷新当前集群" title="刷新当前集群">
                        <ui-icon name="refresh" size="18" ng-class="{'is-spinning': $ctrl.cluster.refreshing}"></ui-icon>
                    </button>
                    <button class="icon-button" type="button" ng-click="$ctrl.openHelp()" aria-label="打开帮助" title="帮助与快捷键">
                        <ui-icon name="help" size="18"></ui-icon>
                    </button>
                    <div class="user-menu-wrap">
                        <button class="user-menu-trigger" type="button" ng-click="$ctrl.userMenuOpen = !$ctrl.userMenuOpen"
                            aria-label="用户菜单" aria-haspopup="menu" ng-attr-aria-expanded="{{$ctrl.userMenuOpen}}">
                            <span class="avatar" aria-hidden="true">KV</span>
                            <span class="user-name">{{$ctrl.account.name || 'KibiKV Operator'}}</span>
                            <ui-icon name="chevron-down" size="14"></ui-icon>
                        </button>
                        <div class="user-popover" ng-if="$ctrl.userMenuOpen" role="menu">
                            <div class="user-popover-heading"><strong>{{$ctrl.account.name || 'KibiKV Operator'}}</strong><span>{{$ctrl.account ? $ctrl.roles[$ctrl.role()] : '集群运维管理员'}}</span></div>
                            <div class="user-popover-row"><span>运行模式</span><b>{{$ctrl.mock ? '本地 Mock' : 'Core API'}}</b></div>
                            <button type="button" role="menuitem" ng-if="$ctrl.globalAdmin" ng-click="$ctrl.usersOpen=true; $ctrl.userMenuOpen=false">管理账号与授权</button>
                            <button type="button" role="menuitem" ng-if="$ctrl.account" ng-click="$ctrl.logout()">退出登录</button>
                            <button type="button" role="menuitem" ng-click="$ctrl.toggleSidebar(); $ctrl.userMenuOpen = false">
                                <ui-icon name="panel" size="16"></ui-icon>{{$ctrl.collapsed ? '展开' : '折叠'}}侧栏
                            </button>
                        </div>
                    </div>
                </div>
            </header>

            <aside class="sidebar" aria-label="KibiKV 集群导航">
                <div class="product-picker" ng-class="{'is-compact': $ctrl.collapsed}">
                    <label for="product-select">当前集群</label>
                    <div class="product-select-wrap">
                        <span class="product-dot" aria-hidden="true"></span>
                        <select id="product-select" ng-model="$ctrl.chosenProduct" ng-change="$ctrl.selectProduct($ctrl.chosenProduct)"
                            ng-options="product as product for product in $ctrl.products" ng-disabled="$ctrl.loadingProducts" title="切换 KibiKV 集群">
                            <option value="" disabled>选择集群</option>
                        </select>
                        <ui-icon name="chevron-down" size="14"></ui-icon>
                    </div>
                </div>
                <nav class="sidebar-navigation">
                    <section ng-repeat="section in $ctrl.menu" class="menu-section">
                        <h2>{{section.label}}</h2>
                        <button type="button" ng-repeat="item in section.items" ng-if="$ctrl.permits(item.page)" ng-click="$ctrl.go(item.page)"
                            ng-class="{active: $ctrl.isActive(item)}" ng-disabled="!$ctrl.route.product"
                            aria-label="{{item.label}}" title="{{item.label}}" ng-attr-aria-current="{{$ctrl.isActive(item) ? 'page' : undefined}}">
                            <ui-icon name="{{item.icon}}" size="18"></ui-icon>
                            <span>{{item.label}}</span>
                            <span class="menu-count" ng-if="item.page === 'proxies' && $ctrl.cluster.proxies.length">{{$ctrl.cluster.proxies.length}}</span>
                            <span class="menu-alert" ng-if="item.page === 'overview' && $ctrl.cluster.totals.issues" title="{{$ctrl.cluster.totals.issues}} 项异常">{{$ctrl.cluster.totals.issues}}</span>
                        </button>
                    </section>
                </nav>
                <div class="sidebar-footer">
                    <div class="sidebar-health" ng-if="!$ctrl.collapsed && $ctrl.route.product">
                        <span class="health-pulse" ng-class="{'has-issues': $ctrl.health() === '需要关注', 'is-unknown': $ctrl.health() !== '运行平稳'}"></span>
                        <div><strong>{{$ctrl.health()}}</strong><small>{{$ctrl.cluster.updatedAt ? ('更新于 ' + ($ctrl.cluster.updatedAt | date:'HH:mm:ss')) : '等待集群数据'}}</small></div>
                    </div>
                    <button class="collapse-button" type="button" ng-click="$ctrl.toggleSidebar()"
                        ng-attr-aria-label="{{$ctrl.collapsed ? '展开侧栏' : '折叠侧栏'}}" title="{{$ctrl.collapsed ? '展开侧栏' : '折叠侧栏'}}">
                        <ui-icon name="{{$ctrl.collapsed ? 'chevrons-right' : 'chevrons-left'}}" size="17"></ui-icon>
                        <span>{{$ctrl.collapsed ? '' : '折叠菜单'}}</span>
                    </button>
                </div>
            </aside>

            <main class="workspace" id="workspace" tabindex="-1">
                <mock-walkthrough ng-if="$ctrl.mock" open="$ctrl.scenariosOpen" route="$ctrl.route" on-close="$ctrl.scenariosOpen=false"></mock-walkthrough>
                <div class="product-loading page-state-wrap" ng-if="$ctrl.loadingProducts">
                    <loading-skeleton variant="page"></loading-skeleton>
                </div>
                <empty-state ng-if="!$ctrl.loadingProducts && $ctrl.productsError" icon="alert" title="无法获取集群列表"
                    description="{{$ctrl.productsError}}" action-label="重新加载" on-action="$ctrl.loadProducts()"></empty-state>
                <empty-state ng-if="!$ctrl.loadingProducts && !$ctrl.productsError && !$ctrl.products.length" icon="database" title="还没有可管理的集群"
                    description="请检查 Core 发现地址和当前账号的集群授权。" action-label="刷新集群列表" on-action="$ctrl.loadProducts()"></empty-state>
                <empty-state ng-if="!$ctrl.loadingProducts && $ctrl.products.length && $ctrl.invalidProduct" icon="alert" title="集群不存在或已移除"
                    description="当前链接中的集群不在可用列表中，请重新选择集群。" action-label="刷新集群列表" on-action="$ctrl.loadProducts()"></empty-state>

                <empty-state ng-if="$ctrl.account && $ctrl.route.product && !$ctrl.invalidProduct && !$ctrl.permits($ctrl.route.page)" icon="lock" title="当前账号无页面权限" description="请切换集群或联系管理员核对授权。" action-label="回到总览" on-action="$ctrl.goHome()"></empty-state>
                <div class="page-container" ng-if="$ctrl.permits($ctrl.route.page) && $ctrl.products.length && $ctrl.route.product && !$ctrl.productsError && !$ctrl.invalidProduct && !$ctrl.loadingProducts" ng-switch="$ctrl.route.page">
                    <overview-page ng-switch-when="overview" product="$ctrl.route.product" section-id="$ctrl.route.id"></overview-page>
                    <proxies-page ng-switch-when="proxies" product="$ctrl.route.product"></proxies-page>
                    <groups-page ng-switch-when="groups" product="$ctrl.route.product"></groups-page>
                    <slots-page ng-switch-when="slots" product="$ctrl.route.product"></slots-page>
                    <sentinels-page ng-switch-when="sentinels" product="$ctrl.route.product"></sentinels-page>
                    <security-page ng-switch-when="security" product="$ctrl.route.product"></security-page>
                    <diagnostics-page ng-switch-when="diagnostics" product="$ctrl.route.product" section-id="$ctrl.route.id"></diagnostics-page>
                    <parameters-page ng-switch-when="parameters" product="$ctrl.route.product"></parameters-page>
                    <leadership-page ng-switch-when="leadership" product="$ctrl.route.product"></leadership-page>
                    <tasks-page ng-switch-when="tasks" product="$ctrl.route.product"></tasks-page>
                    <analysis-page ng-switch-when="analysis" product="$ctrl.route.product" section-id="$ctrl.route.id"></analysis-page>
                    <recovery-page ng-switch-when="recovery" product="$ctrl.route.product"></recovery-page>
                    <migration-page ng-switch-when="migration" product="$ctrl.route.product"></migration-page>
                    <proxy-detail-page ng-switch-when="proxy-detail" product="$ctrl.route.product" resource-id="$ctrl.route.id"></proxy-detail-page>
                    <group-detail-page ng-switch-when="group-detail" product="$ctrl.route.product" resource-id="$ctrl.route.id"></group-detail-page>
                    <sentinel-detail-page ng-switch-when="sentinel-detail" product="$ctrl.route.product" resource-id="$ctrl.route.id"></sentinel-detail-page>
                </div>
            </main>

            <resource-drawer ng-if="$ctrl.globalAdmin" open="$ctrl.usersOpen" title="'管理账号与授权'" subtitle="'KibiKV Console · 全局管理'"
                show-submit="false" width="800" on-close="$ctrl.usersOpen=false">
                <console-accounts ng-if="$ctrl.usersOpen" products="$ctrl.products"></console-accounts>
            </resource-drawer>
            <resource-drawer open="$ctrl.helpOpen" title="'控制台使用指南'" subtitle="'KibiKV Console · 运维工作台'"
                show-submit="false" width="640" on-close="$ctrl.helpOpen = false">
                <div class="help-content">
                    <div class="help-brand" role="group" aria-label="关于 KibiKV"><img src="brand/logo-light.svg" alt="KibiKV" width="140" height="32"><span>1024 Slots. One Logical Database.</span></div>
                    <section ng-if="$ctrl.topic" class="guide-context">
                        <span class="help-index">01</span>
                        <div><h3>当前页面 · {{$ctrl.topic[0]}}</h3><p>{{$ctrl.topic[2]}}</p>
                            <p ng-if="$ctrl.cluster.version">Core · {{$ctrl.cluster.version}}</p>
                            <nav class="guide-actions" aria-label="当前页面帮助" ng-if="$ctrl.doc($ctrl.topic[1])">
                                <a ng-href="{{$ctrl.doc($ctrl.topic[1])}}" target="_blank" rel="noopener noreferrer">操作指南 ↗</a>
                                <a ng-href="{{$ctrl.doc('troubleshooting/')}}" target="_blank" rel="noopener noreferrer">故障排查 ↗</a>
                                <a ng-href="{{$ctrl.doc('reference/versions/')}}" target="_blank" rel="noopener noreferrer">适用版本 ↗</a>
                            </nav>
                            <p ng-if="!$ctrl.doc($ctrl.topic[1])">可在同版用户指南搜索「{{$ctrl.topic[0]}}」。管理员可设置 docs_base_url。</p>
                        </div>
                    </section>
                    <section><span class="help-index">02</span><div><h3>保留你的工作上下文</h3><p>筛选、分页、侧栏状态和监控布局会保存在当前浏览器。抽屉编辑不会触发路由跳转，也不会打断列表滚动位置。</p></div></section>
                    <section><span class="help-index">03</span><div><h3>高风险操作确认</h3><p>删除、提升为主库、重平衡和 PITR 等操作均需二次确认。Rebalance 始终先生成预览，再由你确认执行。</p></div></section>
                    <section class="shortcut-grid"><h3>键盘操作</h3><p><kbd>Esc</kbd><span>关闭抽屉或对话框</span></p><p><kbd>Tab</kbd><span>在控件之间移动焦点</span></p></section>
                    <div class="mock-tip" ng-if="$ctrl.mock"><ui-icon name="info" size="18"></ui-icon><p>当前使用内置 Mock 数据，所有变更仅保存在页面运行态，不会请求真实 Core。移除地址中的 <code>?mock=1</code> 即可返回真实接口。</p></div>
                </div>
            </resource-drawer>
        </div>
    `,
    controller: ['Api', 'Router', 'ClusterStore', 'Preferences', '$rootScope', '$scope', 'VisibleTimeout', 'Guides',
        function (Api, Router, ClusterStore, Preferences, $rootScope, $scope, visibleTimeout, Guides) {
            var ctrl = this;
            ctrl.mock = Api.isMock();
            ctrl.account = Api.account;
            ctrl.globalAdmin = !!Api.account && Api.role('*')==='admin';
            ctrl.roles = {admin:'管理员',operator:'运维人员',reader:'只读人员',auditor:'审计人员',dba:'DBA'};
            ctrl.role = () => Api.role(ctrl.route.product);
            ctrl.permits = page => {
                if (!ctrl.account || !ctrl.route?.product) return true;
                const role=ctrl.role();
                const name=Router.basePage(page);
                if (role==='admin') return true;
                if (role==='auditor') return ['overview','security','leadership'].includes(name);
                if (name==='parameters') return ['operator','dba'].includes(role);
                if (name==='tasks') return ['operator','dba'].includes(role);
                if (name==='security') return role==='operator';
                if (['analysis','migration','recovery'].includes(name)) return role==='dba';
                return !!role;
            };
            ctrl.topVisible = item => item.match.some(ctrl.permits);
            ctrl.openTop = item => ctrl.go(item.match.find(ctrl.permits));
            ctrl.logout = () => Api.request('POST','','/console/logout',{}).then(()=>location.replace('/'),()=>location.reload());
            ctrl.collapsed = Preferences.get('sidebar.collapsed', false);
            ctrl.products = [];
            ctrl.route = Router.parse();
            ctrl.cluster = ClusterStore.state(ctrl.route.product || 'default');
            let topicTab = '';
            $scope.$on('guide:topic', (_, tab) => { topicTab = tab; });
            ctrl.doc = path => Guides.url(ctrl.cluster.config?.docs_base_url, path);
            ctrl.openHelp = () => {
                ctrl.topic = Guides.topic(Router.basePage(ctrl.route.page), topicTab);
                ctrl.helpOpen = true;
                if (ctrl.route.product && !ctrl.invalidProduct && !ctrl.cluster.version) {
                    ClusterStore.load(ctrl.route.product).catch(angular.noop);
                }
            };
            ctrl.topNavigation = [
                {label: '集群总览', page: 'overview', icon: 'grid', match: ['overview']},
                {label: '资源管理', page: 'proxies', icon: 'server', match: ['proxies', 'groups', 'slots', 'sentinels', 'proxy-detail', 'group-detail', 'sentinel-detail']},
                {label: '运维中心', page: 'analysis', icon: 'activity', match: ['analysis', 'recovery', 'security', 'diagnostics', 'leadership', 'tasks', 'parameters']},
                {label: '数据集成', page: 'migration', icon: 'link', match: ['migration']}
            ];
            ctrl.menu = [
                {label: '工作台', items: [{label: '集群总览', page: 'overview', icon: 'grid'}]},
                {label: '资源与拓扑', items: [
                    {label: 'Proxy 实例', page: 'proxies', icon: 'proxy'},
                    {label: 'Group 与 Server', page: 'groups', icon: 'database'},
                    {label: 'slot 分片', page: 'slots', icon: 'slots'},
                    {label: 'Sentinel 高可用', page: 'sentinels', icon: 'shield'}
                ]},
                {label: '运维工具', items: [
                    {label: '安全与限流', page: 'security', icon: 'lock'},
                    {label: '在线诊断', page: 'diagnostics', icon: 'activity'},
                    {label: '参数管理', page: 'parameters', icon: 'settings'},
                    {label: 'Core 高可用', page: 'leadership', icon: 'activity'},
                    {label: '任务中心', page: 'tasks', icon: 'history'},
                    {label: 'RDB 数据分析', page: 'analysis', icon: 'analysis'},
                    {label: 'PITR 数据闪回', page: 'recovery', icon: 'history'}
                ]},
                {label: '数据集成', items: [
                    {label: '数据迁移', page: 'migration', icon: 'link'}
                ]}
            ];

            var discoveryTimer;
            var discoveryRetries = 0;
            var destroyed = false;
            ctrl.health = function () {
                var state = ctrl.cluster;
                if (ctrl.invalidProduct) { return '集群不可用'; }
                if (state.forbidden) { return '无访问权限'; }
                if (state.error) { return '采样失败'; }
                if (!state.updatedAt) { return '等待数据'; }
                if (Date.now() - state.updatedAt.getTime() > 60000) { return '数据已过期'; }
                if (!state.totals.resources) { return '暂无资源'; }
                return state.totals.issues ? '需要关注' : '运行平稳';
            };

            function updateRoute() {
                var route = ctrl.route;
                ctrl.invalidProduct = !!route.product && ctrl.products.indexOf(route.product) < 0;
                ctrl.chosenProduct = ctrl.invalidProduct ? '' : route.product;
                if (route.product && !ctrl.invalidProduct && ['security', 'migration', 'diagnostics'].indexOf(route.page) >= 0) {
                    ClusterStore.load(route.product).catch(angular.noop);
                }
            }

            function applyProducts(products) {
                ctrl.products.forEach(function (product) {
                    if (products.indexOf(product) < 0) { ClusterStore.clear(product); }
                });
                ctrl.products = products;
                ctrl.productsError = '';
                ctrl.cluster = ClusterStore.state(ctrl.route.product || 'default');
                updateRoute();
                if (!ctrl.route.product && products.length) { Router.go(products[0], 'overview'); }
            }

            ctrl.loadProducts = function () {
                if (destroyed || ctrl.discovering) { return; }
                visibleTimeout.cancel(discoveryTimer);
                ctrl.discovering = true;
                ctrl.loadingProducts = !ctrl.products.length && !ctrl.discoveryComplete;
                return Api.list().then(function (products) {
                    if (!destroyed) { applyProducts(products || []); }
                }).catch(function (response) {
                    if (!ctrl.products.length) { ctrl.productsError = Api.errorMessage(response); }
                }).finally(function () {
                    ctrl.loadingProducts = ctrl.discovering = false;
                    ctrl.discoveryComplete = true;
                    if (!destroyed) {
                        if (ctrl.products.length && !ctrl.invalidProduct) { discoveryRetries = 0; }
                        else { discoveryRetries++; }
                        discoveryTimer = visibleTimeout(ctrl.loadProducts, discoveryRetries && discoveryRetries <= 2 ? 5000 : 30000);
                    }
                });
            };
            ctrl.$onDestroy = function () {
                destroyed = true;
                visibleTimeout.cancel(discoveryTimer);
            };
            $scope.$on('products:updated', function (event, products) { applyProducts(products); });

            ctrl.selectProduct = function (product) {
                if (product) {
                    Router.go(product, 'overview');
                }
            };
            ctrl.go = function (page) {
                if (ctrl.route.product) { Router.go(ctrl.route.product, page); }
            };
            ctrl.goHome = function () { ctrl.go('overview'); };
            ctrl.isActive = function (item) {
                return Router.basePage(ctrl.route.page) === item.page || ctrl.route.page === item.page;
            };
            ctrl.isTopActive = function (item) { return item.match.indexOf(ctrl.route.page) >= 0; };
            ctrl.toggleSidebar = function () {
                ctrl.collapsed = !ctrl.collapsed;
                Preferences.set('sidebar.collapsed', ctrl.collapsed);
            };
            ctrl.refresh = function () {
                ctrl.loadProducts();
                if (ctrl.invalidProduct || !ctrl.route.product) { return; }
                if (['security', 'migration', 'analysis'].indexOf(ctrl.route.page) >= 0) {
                    ClusterStore.refresh(ctrl.route.product).catch(angular.noop);
                }
                $rootScope.$broadcast('cluster:refreshRequested', {product: ctrl.route.product});
            };

            $scope.$on('route:changed', function (event, route) {
                if (route.page !== ctrl.route.page) topicTab = '';
                ctrl.helpOpen = false;
                ctrl.route = route;
                ctrl.cluster = ClusterStore.state(route.product || 'default');
                updateRoute();
                if (ctrl.invalidProduct) { ctrl.loadProducts(); }
                ctrl.userMenuOpen = false;
            });
            $scope.$on('cluster:updated', function (event, payload) {
                if (payload.product === ctrl.route.product) { ctrl.cluster = payload.state; }
            });
            ctrl.$onInit = ctrl.loadProducts;
        }
    ]
});

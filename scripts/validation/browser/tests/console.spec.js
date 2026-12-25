'use strict';

const brandEnv = require('../env');

// 全部请求由浏览器拦截，不连接真实 Core，也不需要 cluster.json。
const path = require('path');
const { test, expect } = require('@playwright/test');
const assets = brandEnv('CONSOLE_ASSETS') || path.resolve(__dirname, '../../../../cmd/console/assets');
const origin = 'http://console.test';
const mock = origin + '/?mock=1#/kibikv-demo/';
const real = origin + '/#/demo/';
const snapshots = brandEnv('CONSOLE_SNAPSHOTS');
const errors = new WeakMap();

test.setTimeout(25000);
test.beforeEach(async ({ page }) => {
  const failures = [];
  errors.set(page, failures);
  page.setDefaultTimeout(6000);
  page.on('pageerror', error => failures.push(error.message));
  page.on('console', message => {
    if (message.type() === 'error' && !message.text().includes('Failed to load resource')) {
      failures.push(message.text());
    }
  });
  await page.route('**/*', async route => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const file = url.pathname.slice(1) || 'index.html';
    if (file === 'list') return route.fulfill({ json: ['demo'] });
    if (file === 'topom') return route.fulfill({ json: { stats: {} } });
    if (file.startsWith('api/')) {
      failures.push('未预期的 API 请求 ' + file);
      return route.fulfill({ status: 500 });
    }
    return route.fulfill({ path: path.join(assets, file) });
  });
});
test.afterEach(async ({ page }) => {
  expect(errors.get(page)).toEqual([]);
});

async function snap(page, name) {
  if (snapshots) await page.screenshot({ path: path.join(snapshots, name + '.png'), animations: 'disabled' });
}

test('窄屏保留集群切换和全部导航入口，跳过导航不改路由', async ({ page }) => {
  await page.goto(mock + 'proxies');
  await expect(page.locator('tbody tr').first()).toBeVisible();
  for (const width of [1366, 820, 390, 320]) {
    await page.setViewportSize({ width, height: 800 });
    await page.waitForTimeout(250);
    await snap(page, 'proxies-' + width);
    const menu = page.locator('.sidebar-navigation button');
    const entries = ['集群总览','Proxy 实例','Group 与 Server','slot 分片','Sentinel 高可用','安全与限流','在线诊断','参数管理','任务中心','RDB 数据分析','PITR 数据闪回','数据迁移'];
    await expect(menu).toHaveCount(entries.length);
    for (const [i, name] of entries.entries()) await expect(menu.nth(i)).toHaveAccessibleName(name);
    await expect(menu.last()).toBeInViewport({ ratio: 1 });
    for (const button of await menu.all()) await expect(button).toHaveAccessibleName(/.+/);
    await expect(page.locator('#product-select')).toHaveCSS('opacity', '1');
    await expect(page.locator('.environment-badge')).toBeVisible();
    const badge = await page.locator('.environment-badge').boundingBox();
    const picker = await page.locator('#product-select').boundingBox();
    expect(picker.x + picker.width).toBeLessThanOrEqual(badge.x);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
  }
  await page.locator('.skip-link').focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#workspace')).toBeFocused();
  expect(page.url()).toBe(mock + 'proxies');
  await page.locator('#product-select').selectOption({ label: 'kibikv-order' });
  await expect(page).toHaveURL(/kibikv-order\/overview/);
  await expect(page.locator('.overview-page .metric-card').first()).toBeVisible();
  await snap(page, 'overview-320');
});

test('slot 清除筛选、刷新焦点、间隔上界', async ({ page }) => {
  await page.goto(mock + 'slots');
  const grid = page.locator('button.slot-cell');
  await expect(grid).toHaveCount(1024);
  const group = page.getByLabel('slot Group 筛选');
  await group.selectOption({ index: 1 });
  await group.selectOption({ label: '全部 Group' });
  await expect(grid).toHaveCount(1024);
  await expect(page.locator('.slot-cell[tabindex="0"]')).toHaveCount(1);
  await grid.first().focus();
  await page.keyboard.press('ArrowRight');
  await expect(grid.nth(1)).toBeFocused();
  await page.locator('.topbar [title="刷新当前集群"]').evaluate(node => node.click());
  await page.waitForTimeout(600);
  await expect(grid.nth(1)).toBeFocused();
  await page.locator('button[ng-click="$ctrl.openInterval()"]').click();
  await page.locator('#slots-action-interval').fill('0');
  await page.getByRole('button', { name: '保存执行间隔' }).click();
  await expect(page.locator('.confirm-dialog__details')).toContainText('0 µs');
  await page.locator('.confirm-cancel').click();
  await page.locator('#slots-action-interval').fill('1000001');
  await page.getByRole('button', { name: '保存执行间隔' }).click();
  await expect(page.locator('.resource-drawer')).toContainText('1,000,000');
  await expect(page.locator('.confirm-accept')).toHaveCount(0);
  await page.locator('#slots-action-interval').fill('1000000');
  await page.getByRole('button', { name: '保存执行间隔' }).click();
  await expect(page.locator('.confirm-accept')).toBeVisible();
});

async function checkRecord(parent, phase, kind, expected, forbidden) {
  const r=parent.locator('change-record').first();
  await r.getByRole('button',{name:phase==='plan'?'预览操作计划':'生成结果核对单'}).click();
  const body=r.getByRole('region',{name:'变更记录预览'});
  await body.getByLabel(/对照编号/).fill('2048');
  await body.getByRole('checkbox').first().check();
  const facts=body.locator('.change-facts');
  await expect(facts).toBeVisible();
  await expect(facts).toContainText(expected);
  await expect(body.locator('pre')).toBeHidden();
  await body.getByText('查看完整 Markdown',{exact:true}).click();
  await expect(body.locator('pre')).toBeVisible();
  const preview=await body.locator('pre').textContent();
  expect(preview).toContain(expected);
  expect(preview).toContain('2048');
  expect(preview).toContain('停止与恢复');
  expect(preview).toContain('[x]');
  const page=parent.page();
  const read=async label=>{
    const saved=page.waitForEvent('download');
    await body.getByRole('button',{name:label}).click();
    return require('fs').readFileSync(await (await saved).path(),'utf8');
  };
  expect(await read('导出 Markdown')).toBe(preview);
  const raw=await read('导出脱敏 JSON');
  expect(raw+preview).not.toMatch(/random-ticket|node-[ab]:|10\.20\.|kibikv-demo|example-private-value|example\.test|cart:last|:6379|:19000|\.aof|\/var\/|\/tmp\/|proxy-1-/);
  if(forbidden)expect(raw+preview).not.toContain(forbidden);
  const data=JSON.parse(raw);
  expect(data.phase).toBe(phase);
  expect(data.kind).toBe(kind);
  expect(data.manual_checks.map(x=>x.checked)).toEqual([true,false]);
  expect(data.reference).toBe('2048');
  await r.getByRole('button',{name:'收起记录'}).click();
  return data;
}

test('PITR 关闭时显示原因，禁止新建且不请求任务接口', async ({ page }) => {
  await page.route('**/topom?*', route => route.fulfill({ json: { config: { pitr_enabled: false }, stats: {} } }));
  await page.goto(real + 'recovery');
  const panel = page.locator('.recovery-page');
  await expect(panel).toContainText('PITR 未启用');
  await expect(panel.getByRole('button', { name: '新建闪回任务' })).toBeDisabled();
  await expect(panel.locator('[aria-label="PITR 任务摘要"]')).toHaveCount(0);
});

test('PITR 操作计划与当前记录不含节点或本地路径',async({page})=>{
  await page.setViewportSize({width:390,height:844});
  await page.goto(mock+'recovery');
  await page.locator('tbody tr .table-link').first().click();
  const job=page.locator('.resource-drawer').filter({hasText:'PITR 任务详情'});
  const report=await checkRecord(job,'observation','pitr','成功步骤');
  expect(report.facts['已记录步骤']).toBeGreaterThan(0);
  await page.keyboard.press('Escape');
  await page.getByRole('button',{name:'新建闪回任务'}).first().click();
  await page.locator('#pitr-server-addr').fill('example.test:6379');
  await page.locator('#pitr-truncate-ts').fill('1716000000');
  await page.locator('.resource-drawer__footer .button-primary').click();
  const dialog=page.getByRole('alertdialog');
  const plan=await checkRecord(dialog,'plan','pitr','1716000000');
  expect(plan.facts['截断时刻（Unix 秒）']).toBe(1716000000);
  await expect(dialog.locator('.confirm-accept')).toBeInViewport();
  await dialog.locator('.confirm-cancel').click();
});

test('PITR 拦截毫秒和未来时间，转换需显式确认', async ({ page }) => {
  await page.goto(mock + 'recovery');
  await page.getByRole('button', { name: '新建闪回任务' }).first().click();
  await page.locator('#pitr-server-addr').fill('example.test:6379');
  const time = page.locator('#pitr-truncate-ts');
  const submit = page.locator('.resource-drawer__footer .button-primary');
  await time.fill('1716000000000');
  await submit.click();
  await expect(page.locator('.form-error').last()).toContainText('毫秒');
  await page.getByText('检测到毫秒，转换为 Unix 秒').click();
  await expect(time).toHaveValue('1716000000');
  await time.fill('4102444800');
  await submit.click();
  await expect(page.locator('.form-error').last()).toContainText('不能晚于');
  await expect(page.locator('.confirm-accept')).toHaveCount(0);
});

test('四种 HA 观测、严重度、采样覆盖率与确认内容一致', async ({ page }) => {
  const models = [1, 2, 3, 4].map(id => ({ id, servers: [{ server: 'a:' + id }, { server: 'b:' + id }] }));
  const stats = {};
  for (const { id } of models) {
    stats['a:' + id] = { stats: { used_memory: 0 } };
    stats['b:' + id] = { stats: { master_addr: 'a:' + id, master_link_status: 'up' } };
  }
  stats['a:4'] = { error: { Cause: 'connection refused (private info)' } };
  stats['b:4'].stats.master_link_status = 'down';
  const sample = {
    group: { models, stats },
    sentinels: { model: { servers: ['s:1'] }, masters: { 1: 'a:1', 2: 'b:2', 3: 'c:3' }, stats: { 's:1': { stats: {} } } },
    proxy: { models: [{ token: 'one' }, { token: 'two' }], stats: { one: { stats: { online: true, ops: { qps: 0 } } } } }
  };
  await page.route('**/topom?*', route => route.fulfill({ json: { stats: sample } }));
  await page.goto(real + 'groups');
  const rows = page.locator('tbody tr');
  await expect(rows).toHaveCount(4);
  await expect(rows.locator('[data-key="haState"]')).toHaveText(['OK', '冲突', '冲突', '未知']);
  await expect(rows.last().locator('[data-key="status"]')).toHaveText('错误');
  for (const index of [1, 2, 3]) {
    await rows.nth(index).getByTitle('Resync Group').click();
    const text = page.locator('.confirm-dialog__details');
    await expect(text).toContainText(['b:2', 'c:3', '未知'][index - 1]);
    await expect(text).toContainText('a:' + (index + 1));
    await expect(text).toContainText('demo');
    await page.locator('.confirm-cancel').click();
  }
  await page.locator('.sidebar-navigation').getByRole('button', { name: '集群总览' }).click();
  const cards = page.locator('.overview-metrics');
  await expect(cards).toContainText('部分采样 1/2');
  await expect(cards).toContainText('部分采样 3/4');
  await expect(cards).toContainText('共 11 个实例 · 异常 2 · 未知 1');
  await expect(page.locator('body')).not.toContainText('private info');
  await snap(page, 'overview');
});

test('隐藏选择不能执行，整批取消无写入，刷新后折线更新', async ({ page }) => {
  await page.goto(mock + 'proxies');
  const rows = page.locator('tbody tr');
  const spark = rows.first().locator('sparkline path').first();
  await expect(spark).toBeAttached();
  const first = await spark.getAttribute('d');
  await page.locator('.topbar [title="刷新当前集群"]').click();
  await expect(spark).not.toHaveAttribute('d', first);
  await rows.first().locator('input').check();
  await page.locator('.filter-search input').fill('003');
  await expect(page.locator('.batch-bar')).toContainText('筛选隐藏 1 项');
  await expect(page.getByText('批量移除')).toBeDisabled();
  await page.getByText('清除隐藏项').click();
  await expect(page.locator('.batch-bar')).toHaveCount(0);
  await page.locator('.filter-search input').fill('');
  await page.locator('.data-table-select-all').check();
  await page.getByText('批量移除').click();
  await expect(page.locator('.confirm-dialog__details')).toContainText('force=1');
  await page.getByText('取消整批').click();
  await expect(rows).toHaveCount(4);
  await expect(page.locator('.batch-bar')).toContainText('4');
  expect(await page.evaluate(() => Object.keys(localStorage).filter(k => k.startsWith('codis.console.')))).toEqual([]);
});

test('ACL 过期草稿保留并回读，限流部分下发失败只提示一次', async ({ page }) => {
  let acl = { revision: 4, enabled: true, sync_status: 'ready', users: [{ name: 'app', rules: ['+get'], enabled: true }] };
  let qps = { revision: 4, limit: 100, enabled: true, sync_status: 'ready' };
  const puts = [];
  await page.route('**/api/topom/acl/**', async route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: acl });
    puts.push(route.request().postDataJSON().expected_revision);
    acl = { ...acl, revision: 5 };
    return route.fulfill({ status: 409, json: { Cause: 'acl revision conflict' } });
  });
  await page.route('**/api/topom/proxy/qps-limit/**', async route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: qps });
    qps = { ...qps, revision: 5, limit: 23888, sync_status: 'proxy_sync_failed:proxy1' };
    return route.fulfill({ status: 500, json: { Cause: 'partial failure' } });
  });
  await page.goto(real + 'security');
  await page.locator('#security-panel-acl .table-link').click();
  await page.locator('#acl-user-rules').fill('+get +set');
  await page.getByText('保存用户').click();
  await expect(page.locator('.drawer-error')).toContainText('版本冲突');
  await expect(page.locator('#acl-user-rules')).toHaveValue('+get +set');
  await expect(page.locator('.resource-drawer__footer .button-primary')).toBeDisabled();
  expect(puts).toEqual([4]);
  await page.keyboard.press('Escape');
  await page.locator('#security-tab-qps').click();
  await expect(page.locator('.page-header-row status-tag')).toHaveCount(0);
  await page.getByText('编辑限流').click();
  await page.locator('#qps-limit-input').fill('23888');
  await page.getByText('保存并同步').click();
  await expect(page.locator('.drawer-error')).toContainText('#5 · 23888 QPS · 部分同步失败');
  await expect(page.locator('.resource-drawer [role=alert]')).toHaveCount(1);
  await expect(page.locator('.drawer-error')).toBeFocused();
  await expect(page.locator('#qps-limit-input')).toHaveValue('23888');
  await snap(page, 'qps-failure');
  expect(await page.locator('script[src="mock-api.js"]').count()).toBe(0);
});

test('RDB 丢失记录停止轮询，未知文件长度不显示虚假百分比', async ({ page }) => {
  let gets = 0;
  await page.addInitScript(() => localStorage.setItem('codis.console.rdb-analysis.demo.job-id', '"saved"'));
  await page.route('**/api/topom/rdb-analysis/**', route => {
    gets++;
    if (gets === 1) return route.fulfill({ status: 500, json: { Cause: 'rdb analysis job saved not found' } });
    return route.fulfill({ json: { id: 'saved', status: 'running', bytes_read: 6400, objects_read: 42 } });
  });
  await page.goto(real + 'analysis');
  await expect(page.getByText('忘记本地记录')).toBeVisible();
  await expect(page.locator('body')).not.toContainText('queued');
  await page.waitForTimeout(2000);
  expect(gets).toBe(1);
  await page.getByText('重试', { exact: true }).click();
  await expect(page.locator('.metrics-grid')).toContainText('长度未知');
  await expect(page.locator('.metrics-grid')).toContainText('42 个对象');
  await expect(page.locator('[role=progressbar]')).not.toHaveAttribute('aria-valuenow');
});

test('迁移结束状态与过期采样，10 MiB 日志直接定位末尾、回看并停止轮询', async ({ page }) => {
  const job = { id: 'stop', name: 'old-job', state: 'stopped', exit_code: 1, mode: 'sync',
    stats: { stale: true, consistent: true, write_ops: 789.1, extra_keys: 4 } };
  const offsets = [];
  const size = 10 * 1024 * 1024;
  await page.route('**/api/topom/data-migration/jobs/**', route => route.fulfill({ json: [job] }));
  await page.route('**/api/topom/data-migration/get/**', route => route.fulfill({ json: job }));
  await page.route('**/api/topom/data-migration/log/**', route => {
    const offset = Number(new URL(route.request().url()).searchParams.get('offset'));
    const next = Math.min(size, offset + 65536);
    offsets.push(offset);
    return route.fulfill({ json: { file: 'shake.log', offset, size, next_offset: next,
      truncated: next < size, text: next === size ? 'last-line' : 'older' } });
  });
  await page.goto(real + 'migration');
  const row = page.locator('tbody tr');
  await expect(row).toContainText('采样过期');
  await expect(row).toContainText('异常停止');
  await expect(row).not.toContainText('789.1');
  await expect(page.locator('.metric-card').filter({ hasText: '已完成' }).locator('strong')).toHaveText('0');
  await row.locator('.table-link').click();
  await expect(page.locator('.resource-drawer')).toContainText('last-line');
  await page.waitForTimeout(2250);
  expect(offsets).toEqual([0, size - 65536]);
  await page.getByText('上一段').click();
  await expect(page.locator('.resource-drawer')).toContainText('older');
  await page.getByText('返回最新日志').click();
  await expect(page.locator('.resource-drawer')).toContainText('last-line');
});

test('迁移确认列出目标与过滤范围，切换手动分片不暴露认证信息', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 720 });
  await page.goto(mock + 'migration');
  await expect(page.locator('.migration-page tbody tr').first()).toBeVisible();
  await expect(page.locator('.migration-page tbody tr').nth(2)).toBeInViewport({ ratio: 1 });
  await expect(page.locator('.migration-page .table-actions').first()).toBeInViewport({ ratio: 1 });
  await snap(page, 'migration-1280');
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(250);
  await snap(page, 'migration-390');
  await expect(page.locator('td[data-key="targetDisplay"]').first()).toBeInViewport();
  await expect(page.locator('td[data-key="state"]').first()).toBeInViewport();
  await page.locator('page-header button').first().click();
  await page.locator('#migration-name').fill('example');
  await page.locator('#migration-source-address').fill('source.test:6379');
  await page.locator('#migration-source-password').fill('example-private-value');
  const clear = page.locator('#migration-empty-db');
  await clear.evaluate(node => { node.closest('details').open = true; });
  await clear.check();
  const db = page.locator('#migration-allow-db');
  await db.evaluate(node => { node.closest('details').open = true; });
  await db.fill('1');
  const submit = page.locator('.resource-drawer__footer .button-primary');
  await submit.click();
  const dialog = page.locator('.confirm-dialog');
  await expect(dialog).toContainText('kibikv-demo');
  await expect(dialog).toContainText('10.20.1.20:6379');
  await expect(dialog).toContainText('allow_db · 1');
  await expect(dialog).toContainText('所有 DB');
  await expect(dialog).not.toContainText('example-private-value');
  await snap(page, 'migration-confirm');
  const plan=await checkRecord(dialog,'plan','migration','清空全部目标 DB');
  expect(plan.facts['清空全部目标 DB']).toBe(true);
  await page.locator('.confirm-cancel').click();
  await page.locator('#migration-target-scope-manual').check();
  await page.locator('#migration-target-shards').fill('other.test:6380 0-1023');
  await submit.click();
  await expect(dialog).toContainText('other.test:6380 · slot 0-1023');
  await expect(dialog).not.toContainText('10.20.1.20:6379');
});

test('Rebalance 发送有序计划摘要，计划变更后强制重新预览', async ({ page }) => {
  const { createHash } = require('crypto');
  const digest = createHash('sha256').update('2=1\n12=2\n').digest('hex');
  const calls = [];
  await page.route('**/topom?*', route => route.fulfill({ json: {
    stats: {
      group: { models: [1, 2].map(id => ({ id, servers: [{ server: 'a:' + id }] })) },
      slots: Array.from({ length: 1024 }, (_, id) => ({ id, group_id: 1, action: {} }))
    }
  } }));
  await page.route('**/api/topom/slots/rebalance/**', route => {
    const url = new URL(route.request().url());
    if (url.pathname.endsWith('/0')) return route.fulfill({ json: { 12: 2, 2: 1 } });
    calls.push(url.searchParams.get('expected_plan'));
    return route.fulfill({ status: 409, json: { Cause: 'rebalance plan changed: preview again' } });
  });
  await page.goto(real + 'slots');
  await expect(page.locator('button.slot-cell')).toHaveCount(1024);
  await snap(page, 'slots');
  await checkRecord(page.locator('slots-page'),'observation','scale','已分配 slot');
  await page.getByRole('button', { name: '自动 Rebalance' }).click();
  const submit = page.locator('.resource-drawer__footer .button-primary');
  await submit.click();
  const plan=await checkRecord(page.getByRole('alertdialog'),'plan','scale','G1 × 1');
  expect(plan.facts['计划 slot 数']).toBe(2);
  await page.locator('.confirm-accept').click();
  await expect(page.locator('.drawer-error')).toContainText('重新生成预览');
  await expect(submit).toBeDisabled();
  expect(calls).toEqual([digest]);
});

test('发现列表从空恢复，转发 403 后区分集群移除和拒绝访问', async ({ page }) => {
  let products = [];
  await page.route('**/list', route => route.fulfill({ json: products }));
  await page.route('**/topom?*', route => route.fulfill({ status: 403 }));
  await page.goto(real + 'overview');
  await expect(page.getByText('还没有可管理的集群')).toBeVisible();
  products = ['demo'];
  await page.getByText('刷新集群列表').click();
  await expect(page.locator('.sidebar-health')).toContainText('无访问权限');
  products = ['new'];
  await page.locator('.topbar [title="刷新当前集群"]').click();
  await expect(page.getByText('集群不存在或已移除')).toBeVisible();
  await expect(page.locator('.sidebar-health')).not.toContainText('运行平稳');
  expect(page.url()).toBe(real + 'overview');
});

test('隐藏标签暂停定时采样，恢复后只补一次，离开页面取消定时器', async ({ page }) => {
  let count = 0;
  await page.route('**/api/topom/stats/**', route => {
    count++;
    return route.fulfill({ json: {} });
  });
  await page.clock.install();
  await page.goto(real + 'overview');
  await expect(page.locator('.overview-calm')).toContainText('暂无可监控实例');
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', { value: true, configurable: true });
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await page.clock.fastForward(6000);
  expect(count).toBe(0);
  await page.evaluate(() => {
    delete document.hidden;
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await expect.poll(() => count).toBe(1);
  await page.locator('.sidebar-navigation').getByRole('button', { name: 'Group 与 Server' }).click();
  await expect(page.locator('groups-page')).toBeVisible();
  await page.clock.fastForward(10000);
  expect(count).toBe(1);
});

test('ACL 下发失败可以重推当前版本，QPS 回读失败时不沿用绿色状态', async ({ page }) => {
  let acl = { revision: 2, enabled: false, sync_status: 'ready', users: [] };
  let qpsReadable = true;
  const writes = [];
  await page.route('**/api/topom/acl/**', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: acl });
    if (route.request().url().includes('/acl/sync/')) {
      writes.push('sync');
      acl.sync_status = 'ready';
      return route.fulfill({ json: acl });
    }
    writes.push(route.request().postDataJSON().expected_revision);
    acl = { ...acl, revision: 3, enabled: true, sync_status: 'proxy_sync_failed:p1' };
    return route.fulfill({ status: 500, json: { Cause: 'core reported failure' } });
  });
  await page.route('**/api/topom/proxy/qps-limit/**', route => {
    if (route.request().method() === 'PUT') qpsReadable = false;
    return qpsReadable ? route.fulfill({ json: { revision: 1, sync_status: 'ready', limit: 1 } }) :
      route.fulfill({ status: 502 });
  });
  await page.goto(real + 'security');
  await page.getByRole('button', { name: '启用访问控制' }).click();
  await page.locator('.confirm-accept').click();
  await expect(page.locator('.acl-content')).toContainText('已保存的版本 #3');
  await page.getByRole('button', { name: '重新同步当前版本' }).click();
  await page.locator('.confirm-accept').click();
  await expect(page.locator('.page-header-row')).toContainText('已同步');
  expect(writes).toEqual([2, 'sync']);
  await page.locator('#security-tab-qps').click();
  await page.getByText('编辑限流').click();
  await page.locator('#qps-limit-input').fill('10');
  await page.getByText('保存并同步').click();
  await expect(page.locator('.drawer-error')).toContainText('回读失败');
  await expect(page.locator('.resource-drawer__footer .button-primary')).toBeDisabled();
  await expect(page.locator('.qps-limit-panel .metric-card').filter({ hasText: '同步状态' })).toContainText('同步状态未知');
  await expect(page.locator('.qps-limit-panel')).not.toContainText('已同步');
});

test('资源列表缓存过期重新取数，强制移除前节点恢复则中止', async ({ page }) => {
  let reads = 0;
  const token = 'sample';
  await page.clock.install();
  await page.route('**/topom?*', route => {
    reads++;
    const wrapper = reads === 2 ? { error: { Cause: 'connection refused · confidential' }, unixtime: 1716000000 } :
      { stats: { online: true, ops: { qps: reads } } };
    return route.fulfill({ json: { stats: { proxy: { models: [{ token }], stats: { sample: wrapper } } } } });
  });
  await page.goto(real + 'proxies');
  await expect(page.locator('td[data-key="status"]')).toHaveText('健康');
  await page.locator('.sidebar-navigation').getByRole('button', { name: 'Group 与 Server' }).click();
  await expect(page.locator('groups-page')).toBeVisible();
  await page.clock.fastForward(5500);
  await page.locator('.sidebar-navigation').getByRole('button', { name: 'Proxy 实例' }).click();
  await expect(page.locator('td[data-key="status"]')).toHaveText('错误');
  await page.locator('.table-link').click();
  await expect(page.locator('.resource-detail-page')).toContainText('连接被拒绝');
  await expect(page.locator('.resource-detail-page')).toContainText('2024-05');
  await expect(page.locator('.resource-detail-page')).not.toContainText('confidential');
  await page.getByRole('button', { name: /强制移除/ }).first().click();
  await page.locator('.confirm-accept').click();
  await expect(page.locator('.resource-detail-page')).toContainText('本次未执行');
  expect(reads).toBe(3);
});

test('真实模式与 Mock 隔离相同集群的任务记录，兼容原有集群链接', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('codis.console.rdb-analysis.kibikv-demo.job-id', '"real-job"'));
  await page.goto(mock + 'analysis');
  await expect(page.getByText('还没有 RDB 分析任务')).toBeVisible();
  await page.route('**/list', route => route.fulfill({ json: ['kibikv-demo'] }));
  await page.route('**/api/topom/rdb-analysis/**/real-job?*', route => route.fulfill({ json: { id: 'real-job', status: 'done' } }));
  await page.goto(origin + '/#kibikv-demo');
  await expect(page.locator('.overview-page')).toBeVisible();
  await page.getByRole('button', { name: 'RDB 数据分析' }).click();
  await expect(page.locator('[aria-label="当前分析任务"]')).toContainText('real-job');
});

test('1280px 常用列与操作同屏，额外列可展开收起', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 720 });
  for (const route of ['proxies', 'groups', 'sentinels', 'recovery']) {
    await page.goto(mock + route);
    const table = page.locator('kibikv-data-table').first();
    await expect(table.locator('tbody tr').first()).toBeVisible();
    await snap(page, route + '-1280');
    const scroll = table.locator('.data-table-scroll');
    expect(await scroll.evaluate(node => node.scrollWidth - node.clientWidth), route).toBeLessThanOrEqual(1);
    const width = await table.locator('thead th').count();
    await table.getByText('更多列').click();
    expect(await table.locator('thead th').count()).toBeGreaterThan(width);
    await table.getByText('精简列').click();
    await expect(table.locator('thead th')).toHaveCount(width);
  }
});

test('RDB 上传期间显示传输阶段，响应后切换到实际任务', async ({ page }) => {
  let release;
  const wait = new Promise(resolve => { release = resolve; });
  await page.route('**/api/topom/rdb-analysis/upload/**', async route => {
    await wait;
    await route.fulfill({ json: { id: 'uploaded' } });
  });
  await page.route('**/api/topom/rdb-analysis/*/uploaded?*', route => route.fulfill({
    json: { id: 'uploaded', status: 'done', file_size: 4096, bytes_read: 4096, objects_read: 1 }
  }));
  await page.goto(real + 'analysis');
  await page.getByRole('button', { name: '新建分析' }).first().click();
  await page.locator('#rdb-upload-file').setInputFiles({
    name: 'demo.rdb', mimeType: 'application/octet-stream', buffer: Buffer.alloc(4096)
  });
  await page.locator('.resource-drawer__footer .button-primary').click();
  try {
    await expect(page.getByLabel('文件上传进度')).toBeVisible();
    await expect(page.locator('#rdb-source-panel-upload [role=status]')).toContainText('上传');
  } finally {
    release();
  }
  await expect(page.locator('[aria-label="当前分析任务"]')).toContainText('uploaded');
  await expect(page.locator('[role=progressbar]')).toHaveAttribute('aria-valuenow', '100');
});

test('连续 300 轮刷新后采样窗口、曲线和表格仍正常，零值有效', async ({ page }) => {
  await page.goto(mock + 'proxies');
  await expect(page.locator('.table-link').first()).toBeVisible();
  const result = await page.evaluate(async () => {
    const injector = angular.element(document.body).injector();
    const store = injector.get('ClusterStore');
    const api = injector.get('Api');
    const queue = injector.get('$q');
    const product = 'kibikv-demo';
    let step = 0;
    api.stats = () => {
      const stats = {};
      const models = Array.from({ length: 12 }, (_, id) => {
        const token = 'node-' + id;
        stats[token] = { stats: { online: true, ops: { qps: id + step }, sessions: { alive: 0 } } };
        return { token };
      });
      return queue.resolve({ proxy: { models, stats } });
    };
    let previous;
    for (; step < 300; step++) {
      previous = store.history(product, 'proxy:node-0', 'qps');
      await store.refresh(product);
    }
    const samples = store.history(product, 'proxy:node-0', 'qps');
    return { size: samples.length, same: samples === previous, first: samples[0][1],
      last: samples[samples.length - 1][1], sessions: store.state(product).totals.sessions };
  });
  expect(result).toEqual({ size: 180, same: false, first: 120, last: 299, sessions: 0 });
  await expect(page.locator('tbody tr')).toHaveCount(10);
  await expect(page.locator('tbody tr').first().locator('.sparkline__line')).toHaveAttribute('d', /L100 /);
  await expect(page.locator('tbody tr').first().locator('[data-key=qps]')).toHaveText('299');
});

test('客户端会话跨节点选择、取消和确认终止', async ({ page }) => {
  await page.goto(mock + 'diagnostics');
  await page.getByRole('button', {name: '客户端会话'}).click();
  await expect(page.getByText('已知连接 188')).toBeVisible();
  const box = name => page.getByRole('checkbox', {name, exact: true});
  await box('每 5 秒刷新').check();
  await box('选择 10.20.0.10:11000 连接 1').check();
  await box('选择 10.20.0.11:11001 连接 2').check();
  await expect(box('每 5 秒刷新')).not.toBeChecked();
  const close = page.getByRole('button', {name: '终止已选连接（2）'});
  await close.click();
  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toContainText('10.20.0.10:11000 #1');
  await expect(dialog).toContainText('10.20.0.11:11001 #2');
  await dialog.getByText('取消').click();
  await expect(page.getByText('已知连接 188')).toBeVisible();
  await close.click();
  await dialog.getByText('确认终止').click();
  await expect(page.getByText(/终止结果 · 已请求 2 \/ 2/)).toBeVisible();
  await expect(page.getByText('已知连接 186')).toBeVisible();
  await expect(box('选择 10.20.0.10:11000 连接 1')).toHaveCount(0);
  await expect(box('选择 10.20.0.10:11000 连接 2')).toBeVisible();
});

test('多维限流按节点观察、停用和版本回滚', async ({ page }) => {
  await page.goto(mock + 'security');
  await page.getByRole('tab', {name: '治理策略'}).click();
  const center = page.locator('policy-center');
  const action = name => center.getByRole('button', {name, exact: true}).click();
  const accept = () => page.getByRole('alertdialog').getByText('确认发布').click();
  await action('新增规则');
  await center.getByLabel('规则 ID').fill('order');
  await center.getByLabel('每秒请求数').fill('50');
  await center.getByLabel('来源 IP / CIDR').fill('10.0.0.0/8');
  await center.getByLabel('下发范围').selectOption('selected');
  await action('限时 30 分钟');
  await action('预览变更');
  await expect(center.getByRole('alert')).toContainText('至少选择一个节点');
  await center.getByRole('checkbox', {name:'10.20.0.10:11000'}).check();
  await action('预览变更');
  await expect(page.getByRole('alertdialog')).toContainText('10.0.0.0/8');
  await accept();
  await expect(center.getByRole('table', {name:'当前策略'})).toContainText('仅观察');
  await expect(center.getByRole('table', {name:'策略节点执行结果'}).getByText('order')).toHaveCount(1);
  await action('停用');
  await accept();
  await expect(center).toContainText('已停用');
  await center.getByText('版本记录与回滚').click();
  await action('回滚到 #0');
  await accept();
  await expect(center).toContainText('版本 #3');
  await expect(center).toContainText('尚无规则');
});

test('IP 连接保护与多维限流独立管理', async ({ page }) => {
  await page.goto(mock + 'security');
  await page.getByRole('tab', {name: '治理策略'}).click();
  const center = page.locator('policy-center');
  const kind = center.getByLabel('策略类型');
  await kind.selectOption({label: 'IP 连接保护'});
  await center.getByText('新增规则').click();
  await center.getByLabel('规则 ID').fill('peer-1');
  await center.getByLabel('来源 IP / CIDR').fill('192.0.2.0/24');
  await center.getByLabel('单 IP 连接上限').fill('80');
  await center.getByLabel('每秒新建连接').fill('20');
  await center.getByLabel('运行模式').selectOption('enforce');
  await center.getByText('预览变更').click();
  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toContainText('max_online');
  await dialog.getByText('确认发布').click();
  await expect(center.getByRole('table', {name:'当前策略'})).toContainText('peer-1');
  await kind.selectOption({label: '多维限流'});
  await expect(center).toContainText('尚无规则');
  await kind.selectOption({label: 'IP 连接保护'});
  await expect(center).toContainText('版本 #1');
  await expect(center.getByRole('table', {name:'当前策略'})).toContainText('192.0.2.0/24');
});

test('Server 日志部分节点无权限与类型筛选', async ({ page }) => {
  await page.goto(mock + 'diagnostics');
  await page.getByRole('button', {name:'Server 日志'}).click();
  const panel = page.locator('server-logs-panel');
  await expect(panel.getByText('读取成功 1 / 2 个节点')).toBeVisible();
  await expect(panel.getByText('无权限')).toBeVisible();
  await expect(panel.getByText('执行时间（微秒）')).toBeVisible();
  await panel.getByLabel('记录类型').selectOption('large-reply');
  await panel.getByLabel('节点角色').selectOption('primary');
  await panel.getByText('查询日志').click();
  await expect(panel.getByText('大小（字节）')).toBeVisible();
  await expect(panel.getByText('读取成功 1 / 1 个节点')).toBeVisible();
  await panel.getByLabel('命令', {exact:true}).fill('SET');
  await panel.getByText('查询日志').click();
  await expect(panel.getByText(/当前查询范围内没有/)).toBeVisible();
});

test('热点候选内存确认和整条请求排行', async ({ page }) => {
  await page.goto(mock + 'diagnostics');
  await page.getByRole('button', {name:'热点与流量'}).click();
  const panel = page.locator('traffic-panel');
  await panel.getByRole('button', {name:'确认内存'}).click();
  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toContainText('MEMORY USAGE');
  await dialog.getByText('开始检查').click();
  await expect(panel.getByText(/内存确认 ·/)).toBeVisible();
  await panel.getByText('大请求和大回复排行').click();
  await panel.getByLabel('排行类型').selectOption('large_replies');
  await expect(panel.getByRole('table', {name:'大请求和大回复'})).toContainText('orders');
});

test('诊断按错误码筛选命令并核对样本占比', async ({ page }) => {
  await page.goto(mock + 'diagnostics');
  const table = page.getByRole('table', {name:'异常命令排行'});
  await expect(table.getByRole('row')).toHaveCount(3);
  await page.getByLabel('错误码筛选').selectOption({label:'WRONGTYPE'});
  await expect(table.getByRole('row')).toHaveCount(2);
  await expect(table).toContainText('GET');
  await expect(table).toContainText('2.50%');
  await expect(table).not.toContainText('NOAUTH');
});

test('缓存批次灰度扩展、统一续期和整批撤销', async ({ page }) => {
  await page.goto(mock + 'diagnostics');
  await page.getByRole('button', {name:'限时热键缓存'}).click();
  const panel = page.locator('cache-rules-panel');
  const detail = panel.getByRole('table', {name:'规则命中效果'});
  await panel.locator('#cache-target').selectOption({label:'127.0.0.1:19000'});
  await panel.locator('#cache-key').fill('cache-ui-key');
  await panel.locator('#cache-accept').check();
  await panel.getByText('启用限时缓存').click();
  await expect(panel.getByText('已覆盖 1 / 2 个节点')).toBeVisible();
  await panel.getByText('扩大到全部 / 补发').click();
  const dialog = page.getByRole('alertdialog');
  await expect(dialog).not.toContainText('cache-ui-key');
  await dialog.getByText('允许短暂旧值并确认').click();
  await expect(panel.getByText('已覆盖 2 / 2 个节点')).toBeVisible();
  await expect(detail.locator('tbody tr')).toHaveCount(2);
  await panel.getByText('续期与调整 TTL').click();
  await panel.getByLabel('新值 TTL（毫秒）', {exact:true}).fill('750');
  await panel.getByText('统一更新').click();
  await dialog.getByText('允许短暂旧值并确认').click();
  await expect(detail.getByText('750 ms')).toHaveCount(2);
  await panel.getByRole('button', {name:'整批撤销'}).click();
  await dialog.getByText('确认整批撤销').click();
  await expect(panel.getByText('当前没有生效中的临时规则。')).toBeVisible();
});

test('实时趋势可放大、缩放和释放，资源详情沿用相同图表', async ({page}) => {
  await page.emulateMedia({reducedMotion: 'reduce'});
  await page.goto(mock + 'overview');
  const trend = page.locator('.overview-trend-grid .trend-chart__canvas');
  await expect(trend.locator('svg')).toBeVisible();
  await page.getByRole('button', {name: '暂停自动刷新'}).click();
  await page.getByRole('button', {name: '放大集群 QPS 趋势'}).click();
  const drawer = page.getByRole('dialog', {name:'集群 QPS 趋势'}).locator('.trend-chart__canvas');
  await expect(drawer.locator('svg')).toBeVisible();
  const expanded = await drawer.evaluateHandle(el => window.echarts.getInstanceByDom(el));
  const data = await trend.evaluate(el => window.echarts.getInstanceByDom(el).getOption().series[0].data);
  expect(data.length).toBeGreaterThan(0);
  expect(await expanded.evaluate(c => c.getOption().series[0].data)).toEqual(data);
  expect(await expanded.evaluate(c => c.getOption().animation)).toBe(false);
  await page.setViewportSize({width:390, height:844});
  await expect.poll(() => expanded.evaluate(c => c.getWidth())).toBeLessThan(390);
  await expect.poll(() => expanded.evaluate(c => c.getWidth() === c.getDom().clientWidth)).toBe(true);
  await page.getByRole('button', {name:'关闭抽屉'}).click();
  await expect.poll(() => expanded.evaluate(c => c.isDisposed())).toBe(true);
  await expanded.dispose();
  await expect(trend.locator('svg')).toBeVisible();
  await page.setViewportSize({width:1366, height:900});
  await page.locator('.sidebar-navigation').getByRole('button', {name:'Proxy 实例'}).click();
  await page.locator('proxies-page .table-link').first().click();
  await expect(page.locator('#resource-panel-overview .trend-chart__canvas svg')).toBeVisible();
  await page.getByRole('tab', {name:'监控'}).click();
  const charts = page.locator('.chart-grid .trend-chart__canvas svg');
  await expect.poll(() => charts.count()).toBeGreaterThan(1);
  await page.getByRole('button', {name:'3 列'}).click();
  await expect(page.locator('.chart-grid.columns-3 .trend-chart__canvas svg').first()).toBeVisible();
});

test('历史趋势缺测断线，零值单点可见，清空后能重新查询', async ({page}) => {
  const start = 1716000000;
  let points = [[start, 0], [start+1200, 12], [start+1260, 13]];
  await page.route('**/api/topom/stats/**', route => route.fulfill({json:{}}));
  await page.route('**/api/topom/monitor/history/**', route => route.fulfill({json:{
    enabled:true, status:'ready', scope:'cluster', metric:'qps', step:60,
    rows: points.length ? [{name:'total', points}] : []
  }}));
  await page.goto(real + 'overview');
  await page.getByRole('button', {name:'历史监控'}).click();
  const panel = page.locator('history-panel');
  const canvas = panel.locator('.trend-chart__canvas');
  await expect(canvas.locator('svg')).toBeVisible();
  const line = () => canvas.evaluate(el => {
    const s = window.echarts.getInstanceByDom(el).getOption().series[0];
    return {data:s.data, connect:s.connectNulls, symbols:s.showSymbol};
  });
  expect(await line()).toEqual({
    data:[[start*1000,0], [(start+60)*1000,null], [(start+1200)*1000,12], [(start+1260)*1000,13]],
    connect:false, symbols:true
  });
  points = [];
  await panel.getByText('查询趋势').click();
  await expect(panel.getByText('暂无监控数据')).toBeVisible();
  await expect(canvas.locator('svg')).toHaveCount(0);
  expect(await canvas.evaluate(el => !!window.echarts.getInstanceByDom(el))).toBe(false);
  points = [[start, 0]];
  await panel.getByText('查询趋势').click();
  await expect(canvas.locator('svg')).toBeVisible();
  expect(await line()).toEqual({data:[[start*1000,0]], connect:false, symbols:true});
});

test('图表脚本不可用时仍可浏览排名和事件', async ({page}) => {
  await page.route('**/echarts.common.min.js', route => route.fulfill({contentType:'application/javascript',body:''}));
  await page.goto(mock + 'overview');
  await page.getByRole('button', {name:'历史监控'}).click();
  const panel = page.locator('history-panel');
  await expect(panel.getByText('图表组件不可用')).toBeVisible();
  await expect(panel.getByRole('table', {name:'历史峰值排名'})).toContainText('total');
  await panel.getByText('事件快照').click();
  await expect(panel.getByRole('table', {name:'历史诊断记录'})).toContainText('08db27b3fc0a');
});

test('历史监控多代理对比、事件快照和导出', async ({ page }) => {
  await page.goto(mock+'overview');
  await page.getByRole('button', {name:'历史监控'}).click();
  const p = page.locator('history-panel');
  await p.getByLabel('资源类型').selectOption({label:'Proxy'});
  await p.getByLabel('同期比较').selectOption('week');
  await p.getByLabel('查询范围').selectOption('7d');
  await p.getByText('查询趋势').click();
  await expect(p.getByRole('table',{name:'历史峰值排名'}).locator('tbody tr')).toHaveCount(2);
  const canvas = p.locator('.trend-chart__canvas');
  await expect(canvas.locator('svg')).toBeVisible();
  await expect(canvas.locator('svg path[fill="none"][stroke-linejoin="bevel"]')).toHaveCount(4);
  const chart = await canvas.evaluateHandle(el => window.echarts.getInstanceByDom(el));
  const lines = await chart.evaluate(c => c.getOption().series.map(s => ({
    name: s.name, data: s.data, style: s.lineStyle.type, events: s.markLine.data.map(e => e.xAxis)
  })));
  expect(lines).toHaveLength(4);
  expect(lines.map(line => line.name)).toEqual([
    '10.0.0.2:19000', '10.0.0.2:19000 · 同期', '10.0.0.1:19000', '10.0.0.1:19000 · 同期'
  ]);
  for (const i of [0, 2]) {
    expect(lines[i].style).toBe('solid');
    expect(lines[i + 1].style).toBe('dashed');
    expect(lines[i].data).toHaveLength(25);
    expect(lines[i + 1].data).toEqual(lines[i].data.map(([t, v]) => [t, v - 20]));
  }
  const markers = [lines[0].data[12][0]];
  expect(lines.map(line => line.events)).toEqual([markers, [], [], []]);
  await chart.evaluate(c => c.dispatchAction({type:'legendToggleSelect', name:'10.0.0.2:19000'}));
  expect(await chart.evaluate(c => c.getOption().series.map(s => s.markLine.data.map(e => e.xAxis))))
    .toEqual([[], markers, [], []]);
  await expect(canvas.locator('svg path[fill="none"][stroke-linejoin="bevel"]')).toHaveCount(3);
  await p.getByText('事件快照').click();
  await expect(p.getByRole('table',{name:'历史诊断记录'})).toContainText('08db27b3fc0a');
  const download = page.waitForEvent('download');
  await p.getByText('导出 CSV').click();
  expect((await download).suggestedFilename()).toBe('kibikv-history.csv');
  await page.getByRole('button', {name:'实时概览'}).click();
  await expect(p).toHaveCount(0);
  expect(await chart.evaluate(c => c.isDisposed())).toBe(true);
  await chart.dispose();
});

test('告警中心处理、静默和事件模板', async ({page}) => {
  await page.goto(mock+'overview');
  await page.getByRole('button',{name:'告警中心'}).click();
  const p = page.locator('alerts-panel');
  await p.getByText('认领并停止提醒').click();
  await expect(p.getByRole('table',{name:'当前告警'})).toContainText('已认领');
  await p.getByText('静默 1 小时').click();
  await expect(p.getByRole('table',{name:'告警规则'})).toContainText('静默至');
  await p.getByRole('button',{name:'恢复通知'}).click();
  await p.getByText('新建规则').click();
  await p.getByLabel('规则模板').selectOption({label:'failover · primary'});
  await p.getByLabel('规则 ID').fill('ha-ops');
  await p.getByLabel('oncall').check();
  await p.getByText('保存规则').click();
  await page.getByRole('alertdialog').getByText('确认变更').click();
  const row = p.getByRole('table',{name:'告警规则'}).locator('tbody tr').filter({hasText:'ha-ops'});
  await expect(row).toContainText('oncall');
  await row.getByText('删除').click();
  await page.getByRole('alertdialog').getByText('确认变更').click();
  await expect(row).toHaveCount(0);
  await expect(p.getByRole('table',{name:'告警历史'})).toContainText('删除规则');
});

test('条件追踪限制筛选、隐藏键和按批次清空',async ({page})=>{
  await page.goto(mock+'diagnostics');
  await page.getByRole('button',{name:'条件追踪'}).click();
  const p=page.locator('request-trace');
  await p.getByText('开始追踪').click();
  await expect(p.getByRole('alert')).toContainText('请至少填写');
  await p.getByLabel('命令',{exact:true}).fill('MGET');
  await p.getByLabel('Key',{exact:true}).fill('sensitive-raw-key');
  await p.getByText('开始追踪').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).not.toContainText('sensitive-raw-key');
  await dialog.getByText('确认追踪').click();
  const results=p.getByRole('table',{name:'请求追踪记录'});
  await expect(results).toContainText('979c5dc378bc');
  await expect(p.getByLabel('Key',{exact:true})).toHaveValue('');
  await expect(p.getByLabel('每 3 秒刷新')).toBeChecked();
  await results.getByText('517 µs · 2 分支').click();
  await expect(results).toContainText('往返 375');
  await p.getByText('停止并清空').click();
  await expect(dialog).toContainText('1eab947ce105941c');
  await dialog.getByText('确认停止').click();
  await expect(results).toHaveCount(0);
  await expect(p.getByLabel('每 3 秒刷新')).not.toBeChecked();
});

test('审计日志查询、按键筛选、导出和临时规则',async ({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'审计日志'}).click();
  const p=page.locator('audit-panel');
  const rows=p.getByRole('table',{name:'审计记录'});
  await rows.getByText('变更摘要').click();
  await expect(rows).toContainText('qps=500');
  await rows.getByText('94c8cbc53415').click();
  await expect(rows.locator('tbody tr')).toHaveCount(1);
  await expect(rows).toContainText('SET');
  const download=page.waitForEvent('download');
  await p.getByText('导出本页 JSONL').click();
  expect((await download).suggestedFilename()).toBe('kibikv-audit.jsonl');
  await p.getByText('临时追加业务审计').click();
  await p.getByLabel('键前缀',{exact:true}).fill('test-no-log-secret');
  await p.getByText('开启临时审计').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).not.toContainText('test-no-log-secret');
  await dialog.getByText('确认开启').click();
  await expect(p).toContainText('开启确认 1 / 1');
  await expect(p.getByLabel('键前缀',{exact:true})).toHaveValue('');
  await p.getByText('停止临时审计').click();
  await dialog.getByText('确认停止').click();
  await expect(p).toContainText('停止确认 1 / 1');
});

test('IP 访问控制地址组模板、草稿试算和临时白名单',async ({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'治理策略'}).click();
  const p=page.locator('policy-center');
  await p.getByLabel('策略类型').selectOption({label:'IP 访问控制'});
  const dialog=page.getByRole('alertdialog');
  await p.getByText('新增规则').click();
  await p.getByLabel('规则 ID').fill('office');
  await p.getByLabel('访问动作').selectOption({label:'地址组模板'});
  await p.getByText('填入本机回环').click();
  await p.getByText('预览变更').click();
  await expect(dialog).toContainText('127.0.0.0/8');
  await dialog.getByText('确认发布').click();
  await p.getByText('新增规则').click();
  await p.getByLabel('规则 ID').fill('local');
  await p.getByLabel('访问动作').selectOption({label:'白名单'});
  await p.getByText('预览变更').click();
  await expect(p.getByRole('alert')).toContainText('请填写来源');
  await p.getByLabel('地址组 office').check();
  await p.getByLabel('运行模式').selectOption('enforce');
  await p.getByText('限时 30 分钟').click();
  await p.getByLabel('试算来源 IP').fill('192.0.2.2');
  await p.getByText('试算草稿').click();
  await expect(p).toContainText('执行拒绝');
  await expect(p).toContainText('版本 #1');
  await p.getByText('预览变更').click();
  await expect(dialog).toContainText('拒绝未命中');
  await dialog.getByText('确认发布').click();
  await expect(p.getByRole('table',{name:'当前策略'})).toContainText('白名单 · office');
});

test('高危命令管控校验多键例外并灰度启用',async ({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'治理策略'}).click();
  const p=page.locator('policy-center');
  await p.getByLabel('策略类型').selectOption({label:'高危命令管控'});
  await p.getByText('新增规则').click();
  await p.getByLabel('规则 ID').fill('delete-guard');
  await p.getByText('填入删除命令').click();
  await p.getByLabel('Key',{exact:true}).fill('demo-key');
  await p.getByLabel('处理动作').selectOption({label:'例外放行'});
  await p.getByText('预览变更').click();
  await expect(p.getByRole('alert')).toContainText('例外放行不能限定');
  await p.getByLabel('处理动作').selectOption({label:'拒绝'});
  await p.getByLabel('下发范围').selectOption('selected');
  await p.getByRole('checkbox',{name:'10.20.0.10:11000'}).check();
  await p.getByText('预览变更').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('UNLINK');
  await dialog.getByText('确认发布').click();
  await expect(p.getByRole('table',{name:'当前策略'})).toContainText('拒绝 DEL、UNLINK、GETDEL');
  await expect(p.getByRole('table',{name:'策略节点执行结果'}).getByText('delete-guard')).toHaveCount(1);
});

test('AUTH 防暴破按节点查看并确认解除单个锁定',async ({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'AUTH 防暴破'}).click();
  const p=page.locator('auth-guard-panel');
  await expect(p.getByRole('table',{name:'认证保护状态'})).toContainText('仅汇总');
  await p.getByLabel('精确 IP').fill('192.0.2.9');
  await p.getByText('查询来源').click();
  await expect(p).toContainText('没有匹配的来源');
  await p.getByLabel('精确 IP').fill('192.0.2.23');
  await p.getByText('查询来源').click();
  await p.getByRole('button',{name:'手动解锁'}).click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('10.0.0.1:19000');
  await expect(dialog).toContainText('192.0.2.23');
  await dialog.getByText('确认解锁').click();
  await expect(p).toContainText('已解锁 10.0.0.1:19000 上的 192.0.2.23');
  await expect(p.getByRole('button',{name:'手动解锁'})).toHaveCount(0);
});

async function managedConsole(page,account) {
  const html=require('fs').readFileSync(path.join(assets,'index.html'),'utf8')
    .replace('<!--CONSOLE_ACCOUNT-->','<script id="console-user" type="application/json">'+JSON.stringify(account)+'</script>');
  await page.route(origin+'/',route=>route.fulfill({contentType:'text/html',body:html}));
}
test('管理账号按集群编辑权限且确认框不显示密码',async ({page})=>{
  const admin={name:'supervisor',grants:{'*':'admin'}};
  await managedConsole(page,admin);
  await page.route('**/api/topom/stats/**',route=>route.fulfill({json:{}}));
  await page.route('**/console/audit?*',route=>route.fulfill({json:{records:[]}}));
  let request;
  await page.route('**/console/accounts',route=>{
    if(route.request().method()==='PUT'){
      request=route.request();
      return route.fulfill({json:{revision:2,accounts:[admin,request.postDataJSON().account]}});
    }
    return route.fulfill({json:{revision:1,accounts:[admin]}});
  });
  await page.goto(real+'overview');
  await page.getByRole('button',{name:'用户菜单'}).click();
  await page.getByRole('menuitem',{name:'管理账号与授权'}).click();
  const p=page.locator('console-accounts');
  await p.getByText('新增账号').click();
  await p.getByLabel('账号名').fill('test-user');
  await p.getByLabel('新密码').fill('mock-only-private-password');
  await p.getByLabel('授权范围').fill('demo');
  await p.getByRole('combobox',{name:'角色',exact:true}).selectOption({label:'运维人员'});
  await p.getByText('增加授权').click();
  await p.getByLabel('授权范围').last().fill('demo2');
  await p.getByText('保存授权').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).not.toContainText('mock-only-private-password');
  await expect(dialog).toContainText('operator');
  await dialog.getByText('确认变更').click();
  await expect(p.getByRole('table',{name:'管理账号列表'})).toContainText('test-user');
  expect(request.headers()['x-codis-console']).toEqual('1');
  expect(request.postDataJSON().account.grants).toEqual({demo:'operator',demo2:'reader'});
  expect(request.postDataJSON().expected_revision).toEqual(1);
});
test('管理模式审计员只看到审计页签和查询入口',async ({page})=>{
  await managedConsole(page,{name:'logs',grants:{demo:'auditor'}});
  await page.route('**/api/topom/audit/*',route=>route.fulfill({json:{sources:[],records:[]}}));
  await page.goto(real+'security');
  await expect(page.getByRole('tab',{name:'审计日志'})).toBeVisible();
  await expect(page.getByRole('tab',{name:'访问控制'})).toHaveCount(0);
  await expect(page.locator('audit-panel')).toContainText('查询审计');
  await expect(page.getByText('临时追加业务审计')).toHaveCount(0);
  await page.getByRole('button',{name:'用户菜单'}).click();
  await expect(page.getByRole('menuitem',{name:'管理账号与授权'})).toHaveCount(0);
  await expect(page.getByRole('menuitem',{name:'退出登录'})).toBeVisible();
});

test('TLS 证书按管理和业务入口展示指纹与近期过期提醒',async ({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'TLS 证书'}).click();
  const p=page.locator('tls-panel');
  await expect(p).toContainText('使用 HTTPS');
  const table=p.getByRole('table',{name:'入口证书状态'});
  await expect(table).toContainText('双向 TLS');
  await expect(table).toContainText('即将到期 · 17 天');
  await expect(table).toContainText('Proxy ·');
  await expect(table).toContainText('未启用或未上报');
  await table.locator('summary').first().click();
  await expect(table.getByText('ac52'.repeat(16))).toBeVisible();
});

test('驻留缓存按 DB 过滤、清理指定条目与全节点清理保留规则',async ({page})=>{
  await page.goto(mock+'diagnostics');
  await page.getByRole('button',{name:'限时热键缓存'}).click();
  const p=page.locator('cache-rules-panel');
  const dialog=page.getByRole('alertdialog');
  await p.getByText('查看条目').first().click();
  await expect(p.getByRole('table',{name:'驻留条目'})).toContainText('230 ms');
  await p.getByLabel('条目 DB').fill('1');
  await p.getByText('查询驻留条目').click();
  await expect(p).toContainText('没有符合条件的驻留条目');
  await p.getByLabel('条目 DB').fill('0');
  await p.getByText('查询驻留条目').click();
  await p.getByText('清理此条').click();
  await expect(dialog).toContainText('slot 42');
  await dialog.getByText('确认清理').click();
  await expect(p).toContainText('已清理 1 条');
  await p.locator('#cache-target').selectOption({label:'127.0.0.1:19000'});
  await p.locator('#cache-key').fill('mock-private-key');
  await p.getByText('只清理此键').click();
  await expect(dialog).not.toContainText('mock-private-key');
  await dialog.getByText('取消').click();
  await expect(p.locator('#cache-key')).toHaveValue('');
  await p.locator('#cache-key').fill('mock-private-key');
  await p.locator('#cache-accept').check();
  await p.getByText('启用限时缓存').click();
  await expect(p).toContainText('已覆盖 1 / 2 个节点');
  await p.getByText('清理全部节点缓存').click();
  await expect(dialog).toContainText('127.0.0.1:19001');
  await dialog.getByText('确认清理').click();
  await expect(p).toContainText('已确认 2 / 2 个目标节点');
  await expect(p).toContainText('已覆盖 1 / 2 个节点');
});

test('自动热点缓存先验证范围与旧读确认再发布和回滚',async ({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'治理策略'}).click();
  const p=page.locator('policy-center');
  await p.getByLabel('策略类型').selectOption({label:'自动热点缓存'});
  await p.getByText('新增规则').click();
  await p.getByLabel('规则 ID').fill('auto-test');
  await p.getByLabel('运行模式').selectOption('enforce');
  await p.getByText('预览变更').click();
  await expect(p.getByRole('alert')).toContainText('业务键前缀');
  await p.getByLabel('业务键前缀').fill('catalog:');
  await p.getByText('预览变更').click();
  await expect(p.getByRole('alert')).toContainText('允许短时间旧读');
  await p.getByLabel('业务允许短时间旧读').check();
  await p.getByText('预览变更').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('可能在 TTL 内返回旧值');
  await dialog.getByText('确认发布').click();
  await expect(p.getByRole('table',{name:'自动缓存节点执行结果'})).toContainText('执行中');
  await p.getByText('版本记录与回滚').click();
  await p.getByText('回滚到 #0').click();
  await dialog.getByText('确认发布').click();
  await expect(p).toContainText('尚无规则');
});

test('实例报告区分缺测和容量风险，筛选后仍导出同一份完整报告',async ({page})=>{
  await page.goto(mock+'diagnostics');
  await page.getByRole('button',{name:'健康诊断报告'}).click();
  const p=page.locator('health-report');
  await expect(p).toContainText('主库内存 88.5%');
  await expect(p).toContainText('1 项无法判断');
  await p.getByLabel('风险等级').selectOption({label:'证据不足'});
  await expect(p).not.toContainText('主库内存');
  await expect(p).toContainText('样本距今 27 秒');
  const download=page.waitForEvent('download');
  await p.getByText('导出报告 JSON').click();
  const file=await download;
  const payload=JSON.parse(require('fs').readFileSync(await file.path(),'utf8'));
  expect(payload.findings.map(v=>v.code)).toEqual(['memory_pressure','missing_sample']);
  await p.getByLabel('资源筛选').fill('Group 2');
  await expect(p).toContainText('没有匹配的记录');
  await p.getByLabel('风险等级').selectOption('');
  await expect(p).toContainText('评估扩容空间');
});

test('参数模板、灰度差异、只读引擎信息和按基准版本回滚',async({page})=>{
  await page.goto(mock+'parameters');
  const p=page.locator('parameters-page');
  const dialog=page.getByRole('alertdialog');
  await p.getByLabel('搜索参数').fill('cache');
  await expect(p.getByRole('table',{name:'参数目录'})).toContainText('修改后重启');
  await p.getByRole('combobox',{name:'组件',exact:true}).selectOption('valkey');
  await p.getByText('maxmemory',{exact:true}).click();
  await expect(p.getByRole('table',{name:'逐节点参数'})).toContainText('1073741824');
  await p.getByRole('combobox',{name:'组件',exact:true}).selectOption('proxy');
  await p.getByText('新增参数组').click();
  await p.getByLabel('名称',{exact:true}).fill('template-A');
  await p.getByLabel('仅保存为模板').check();
  await p.getByRole('checkbox',{name:'session_max_pipeline'}).check();
  await p.getByLabel('session_max_pipeline 参数值').fill('550');
  await p.getByText('预览配置差异').click();
  await expect(dialog).toContainText('模板');
  await dialog.getByText('确认变更').click();
  await p.getByText('使用模板').click();
  await p.getByLabel('名称',{exact:true}).fill('canary');
  await p.getByText('预览配置差异').click();
  await expect(p.getByRole('alert')).toContainText('请指定节点');
  await p.locator('form').getByRole('checkbox').nth(1).check();
  await p.getByText('预览配置差异').click();
  await expect(dialog).toContainText('550');
  await checkRecord(dialog,'plan','parameters','变更项数','canary');
  await dialog.getByText('确认变更').click();
  await expect(p).toContainText('当前版本 #2');
  const receipt=await checkRecord(p,'observation','parameters','就绪入口数','template-A');
  expect(receipt.facts['配置修订']).toBe(2);
  await p.getByRole('tab',{name:'运行参数'}).click();
  await p.getByLabel('仅显示差异').check();
  await p.getByRole('button',{name:'session_max_pipeline'}).click();
  await expect(p.getByRole('table',{name:'逐节点参数'})).toContainText('550');
  await p.getByRole('tab',{name:'配置历史'}).click();
  await expect(p.getByRole('table',{name:'参数版本差异'})).toContainText('canary');
  await p.getByText('回滚到基准版本').click();
  await expect(dialog).toContainText('回滚到 #1');
  await dialog.getByText('确认变更').click();
  await expect(p).toContainText('当前版本 #3');
  await expect(p).not.toContainText('canary');
});

test('任务中心定时批量探测、取消与待核对归档',async({page})=>{
  await page.goto(mock+'tasks');
  const p=page.locator('tasks-page');
  const dialog=page.getByRole('alertdialog');
  const jobs=p.getByRole('table',{name:'调度任务'});
  await expect(p.getByText('已读取 362',{exact:false})).toBeVisible();
  await p.getByText('创建任务').click();
  await p.getByLabel('选择操作').selectOption({label:'Proxy 批量探测'});
  await p.getByText('预览任务').click();
  await expect(p.getByRole('alert')).toContainText('请选择');
  const d=new Date(Date.now()+3600000);
  await p.locator('input[type=datetime-local]').fill(new Date(+d-d.getTimezoneOffset()*60000).toISOString().slice(0,16));
  await p.getByRole('checkbox').first().check();
  await p.getByText('预览任务').click();
  await dialog.getByText('确认操作').click();
  await expect(jobs).toContainText('已排队');
  await p.getByText('取消任务').click();
  await dialog.getByText('确认操作').click();
  await expect(jobs).toContainText('已取消');
  await p.getByLabel('任务状态').selectOption({label:'待核对'});
  await p.getByText('日志',{exact:true}).click();
  await expect(p).toContainText('Core 已重启');
  await p.getByText('核对并归档').click();
  await expect(dialog).toContainText('归档不会重试');
  await dialog.getByText('确认操作').click();
  await p.getByLabel('任务状态').selectOption({label:'已归档'});
  await expect(jobs).toContainText('已归档');
  await expect(jobs).not.toContainText('重试');
});

test('读写分离校验只读副本与写后窗口，展示按节点读分布',async({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'治理策略'}).click();
  const p=page.locator('policy-center');
  await p.getByLabel('策略类型').selectOption({label:'智能读写分离'});
  await p.getByText('新增规则').click();
  await p.getByLabel('规则 ID').fill('read-rule');
  await p.getByLabel('账号',{exact:true}).fill('readonly');
  await p.getByLabel('运行模式').selectOption('enforce');
  await p.getByLabel('读路由').selectOption({label:'只读副本'});
  await p.getByLabel('写后读主窗口').fill('250');
  await p.getByText('预览变更').click();
  await expect(p.getByRole('alert')).toContainText('冲突');
  await p.getByLabel('读路由').selectOption({label:'同机房副本优先'});
  await p.getByLabel('允许有键').check();
  await p.getByLabel('开始降权差距').fill('1048576');
  await p.getByText('预览变更').click();
  await expect(p.getByRole('alert')).toContainText('须小于最大复制差距');
  await p.getByLabel('开始降权差距').fill('524288');
  await p.getByText('预览变更').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('副本可能返回旧数据');
  await dialog.getByText('确认发布').click();
  await expect(p.getByRole('table',{name:'读流量分布'})).toContainText('read-rule');
  await expect(p.getByRole('table',{name:'副本采样'})).toContainText('样本有效');
  await expect(p.getByRole('table',{name:'副本采样'})).toContainText('50%');
  await expect(p.getByRole('progressbar',{name:'副本基础权重'}).first()).toHaveAttribute('value','50');
  await expect(p.getByRole('table',{name:'当前策略'})).toContainText('readonly');
});

test('容量趋势按 Group 展示，缩容模拟保留原数据量',async ({page})=>{
  await page.goto(mock+'slots');
  await page.getByRole('button',{name:'容量分析',exact:true}).click();
  const p=page.locator('capacity-panel');
  await expect(p.getByRole('table',{name:'Group 容量排行'})).toContainText('8.0 天');
  await expect(p.getByRole('table',{name:'高流量 slot'})).toContainText('777');
  await p.getByRole('button',{name:'Group 2',exact:true}).click();
  await expect(p.getByRole('heading',{name:'Group 2 已用 MiB'})).toBeVisible();
  await expect(p.locator('trend-chart')).toContainText('4096');
  await p.getByLabel('预测天数').fill('91');
  await expect(p.getByText('重新评估')).toBeDisabled();
  await p.getByLabel('预测天数').fill('14');
  await p.getByLabel('模拟移除').selectOption('2');
  await p.getByText('重新评估').click();
  await expect(p).toContainText('移除 Group 2 后');
  await expect(p).toContainText('剩余总容量不足');
  await expect(page.locator('button.slot-cell')).toHaveCount(1024);
});

test('智能均衡核对权重、流量和不可拆热点，参数变化清除预览',async({page})=>{
  await page.goto(mock+'slots');
  await page.getByRole('button',{name:'智能均衡',exact:true}).click();
  const p=page.locator('balance-panel');
  await p.getByLabel('Group 权重').fill('1:2,1:4');
  await p.getByText('计算建议').click();
  await expect(p.getByRole('alert')).toContainText('每组仅填一次');
  await p.getByLabel('Group 权重').fill('1:2,2:2');
  await p.getByText('计算建议').click();
  await expect(p.getByRole('table',{name:'预计负载变动'})).toContainText('800.0 → 650.0');
  await expect(p).toContainText('迁移 slot 无法拆开一个热点');
  await p.getByLabel('均衡依据').selectOption('bandwidth');
  await expect(p.getByRole('table',{name:'预计负载变动'})).toHaveCount(0);
  await p.getByText('计算建议').click();
  await expect(p.getByRole('table',{name:'建议迁移明细'})).toContainText('1 → 2');
  await p.getByLabel('均衡依据').selectOption('weighted');
  await p.getByText('计算建议').click();
  await expect(p.getByRole('table',{name:'预计负载变动'})).toContainText('513 → 512');
  await expect(p).not.toContainText('未归属流量');
});

test('容量均衡有可靠依据才出现提交按钮，逐个 slot 确认后入队',async({page})=>{
  await page.goto(mock+'slots');
  await page.getByRole('button',{name:'智能均衡',exact:true}).click();
  const p=page.locator('balance-panel');
  await p.getByText('计算建议').click();
  await expect(p).toContainText('仅提供建议');
  await expect(p.getByText('核对并提交 slot 迁移')).toHaveCount(0);
  await p.getByLabel('均衡依据').selectOption('capacity');
  await p.getByText('计算建议').click();
  await expect(p.getByRole('table',{name:'slot 容量依据'})).toContainText('通过');
  await p.getByText('核对并提交 slot 迁移').click();
  const d=page.getByRole('alertdialog');
  await expect(d).toContainText('slot 21');
  await d.getByText('确认提交 slot 迁移').click();
  await expect(p).toContainText('已提交 1 个 slot');
  await expect(p.getByText('核对并提交 slot 迁移')).toHaveCount(0);
  await p.getByText('核对上次均衡效果').click();
  await expect(p.getByRole('table',{name:'slot 迁移前后效果'})).toContainText('513 → 512 → 512');
});

test('slot 迁移自适应调速校验阈值、执行窗口和版本回滚',async({page})=>{
  await page.goto(mock+'slots');
  await page.getByText('slot 迁移调速',{exact:true}).click();
  const p=page.locator('migration-pace');
  await p.getByText('编辑策略').click();
  await p.getByLabel('调速模式').selectOption({label:'自适应'});
  await p.getByLabel('开始时间').fill('23:00');
  await p.getByLabel('结束时间').fill('02:00');
  await p.getByLabel('暂停 P99').fill('4000');
  await p.getByText('预览策略').click();
  await expect(p.getByRole('alert')).toContainText('暂停阈值');
  await p.getByLabel('暂停 P99').fill('30000');
  await p.getByText('预览策略').click();
  const d=page.getByRole('alertdialog');
  await expect(d).toContainText('不会解除手工暂停');
  await d.getByText('确认更新').click();
  await expect(p).toContainText('延迟偏高');
  await p.getByText('历史版本与回滚').click();
  await p.getByText('回滚到 #0').click();
  await d.getByText('确认更新').click();
  await expect(p).toContainText('slot 迁移调速 · #2');
  await expect(p).toContainText('可执行 · 关闭');
});

test('RDB 多组联合报告、时间差、缺组提示和导出',async({page})=>{
  await page.goto(mock+'analysis');
  await page.getByText('多 Group 联合分析').click();
  const p=page.locator('rdb-report');
  await expect(p).toContainText('已选 3 组');
  await p.getByText('生成联合报告').click();
  await expect(p).toContainText('120 秒');
  await expect(p).toContainText('覆盖全部当前主库');
  await expect(p.getByRole('table',{name:'大 Key 排名'})).toContainText('order:items');
  await p.getByText('最长子元素',{exact:true}).click();
  await expect(p).toContainText('user:summary');
  await p.getByText('TTL 分布',{exact:true}).click();
  await expect(p.getByRole('table',{name:'TTL 分布'})).toContainText('2,034');
  await p.getByLabel('Group 2 快照').selectOption({label:'不计入本次分析'});
  await expect(p.getByText('120 秒')).toHaveCount(0);
  await p.getByText('生成联合报告').click();
  await expect(p).toContainText('缺少 Group 2');
  const saved=page.waitForEvent('download');
  await p.getByText('导出报告 JSON').click();
  const report=JSON.parse(await require('fs').promises.readFile(await (await saved).path(),'utf8'));
  expect(report.missing).toEqual([2]);
  expect(report.groups.map(g=>g.group)).toEqual([1,3]);
  await page.getByText('单文件分析').click();
  await expect(page.getByText('还没有 RDB 分析任务')).toBeVisible();
});

test('RDB 联合逐组读取只拉取已有文件且不混入上次结果',async({page})=>{
  const active=[],done=[];
  await page.route('**/api/topom/rdb-analysis/**',async route=>{
    const req=route.request(), path=new URL(req.url()).pathname;
    const groups=[{id:1,primary:'a'},{id:2,primary:'b'}];
    const jobs=[{job:'old',group:2,status:'done',origin:'primary'},...done];
    if(path.includes('/catalog/')) return route.fulfill({json:{groups,jobs,remote:true,retained:5}});
    if(path.includes('/remote-fetch/')){
      const addr=req.postDataJSON().server_addr;
      active.push(addr);
      if(addr==='b')return route.fulfill({status:500,json:{Cause:'missing file'}});
      return route.fulfill({json:{id:'new'}});
    }
    if(path.endsWith('/new')){
      done.push({job:'new',group:1,status:'done',origin:'primary'});
      return route.fulfill({json:{status:'done'}});
    }
    return route.abort();
  });
  await page.goto(real+'analysis');
  await page.getByText('多 Group 联合分析').click();
  const p=page.locator('rdb-report');
  await p.getByText('逐组拉取主库快照').click();
  await page.getByRole('alertdialog').getByText('开始拉取').click();
  await expect(p.getByRole('alert')).toContainText('missing file');
  expect(active).toEqual(['a','b']);
  await expect(p.getByLabel('Group 2 快照')).toHaveValue('');
  await expect(p).toContainText('已选 1 组');
});

test('RDB 历史对比按时间加入、查看榜外变化与导出',async({page})=>{
  await page.goto(mock+'analysis');
  await page.getByText('多 Group 联合分析').click();
  const p=page.locator('rdb-report'), h=p.locator('rdb-history');
  await p.getByLabel('Group 2 快照').selectOption('');
  await p.getByLabel('Group 3 快照').selectOption('');
  const choice=p.getByLabel('Group 1 快照');
  await choice.selectOption('previous-1');
  await h.getByText('加入当前选择').click();
  await h.getByText('加入当前选择').click();
  await expect(h.getByRole('alert')).toContainText('与上期相同');
  await choice.selectOption('snapshot-1');
  await h.getByText('加入当前选择').click();
  await h.getByText('对比历史快照').click();
  await expect(h.getByRole('table',{name:'快照内存趋势'}).locator('tbody tr')).toHaveCount(2);
  await expect(h).toContainText('account:profile');
  await h.getByRole('button',{name:/新增/}).click();
  await expect(h).toContainText('account:recent');
  await h.getByRole('button',{name:/消失/}).click();
  await expect(h).toContainText('account:past');
  const file=page.waitForEvent('download');
  await h.getByText('导出对比 JSON').click();
  const report=JSON.parse(await require('fs').promises.readFile(await (await file).path(),'utf8'));
  expect(report.diff.growth.top[0].delta).toBe(896);
  await h.getByText('移除此期').first().click();
  await expect(h.getByText('对比历史快照')).toBeDisabled();
});

test('RDB 未建索引仍显示汇总且不把缺失数据说成无差异',async({page})=>{
  await page.route('**/api/topom/rdb-analysis/**',route=>{
    if(route.request().method()==='POST')return route.fulfill({json:{ordered:false,points:[{size:100},{size:120}],change:20,key_change:1,reason:'index_required'}});
    return route.fulfill({json:{jobs:['one','two'].map(job=>({group:1,job,origin:'primary',status:'done'})),groups:[{id:1}],retained:16}});
  });
  await page.goto(real+'analysis');
  await page.getByText('多 Group 联合分析').click();
  const h=page.locator('rdb-history');
  await h.getByText('加入当前选择').click();
  await page.getByLabel('Group 1 快照').selectOption('two');
  await h.getByText('加入当前选择').click();
  await h.getByText('对比历史快照').click();
  await expect(h).toContainText('仅展示总量');
  await expect(h).toContainText('时间未知');
  await expect(h.getByText('本分类没有差异。')).toHaveCount(0);
});

test('备份归档逐组复核 S3 补传、清单与新建归档',async({page})=>{
  await page.goto(mock+'analysis');
  await page.getByRole('button',{name:'备份归档'}).click();
  const p=page.locator('backup-sets');
  const dr=p.getByRole('region',{name:'灾备就绪度'});
  await expect(dr).toContainText('无候选集');
  await expect(p).toContainText('本地 + S3');
  await expect(p).toContainText('远端清单未确认');
  await expect(p).toContainText('各组快照生成时间不同');
  await expect(p.getByRole('table',{name:'备份文件'})).toContainText('S3 上传失败');
  await p.getByText('上传至 S3').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('不覆盖');
  await dialog.getByText('确认上传').click();
  await expect(p).toContainText('远端清单已核验');
  await expect(dr).toContainText('尚无独立回读证据');
  await expect(p.getByRole('table',{name:'备份文件'})).not.toContainText('S3 上传失败');
  await p.getByText('采集时拓扑与清单').click();
  await expect(p.getByRole('table',{name:'备份拓扑'})).toContainText('6379');
  const saved=page.waitForEvent('download');
  await p.getByText('导出详情 JSON').click();
  const item=JSON.parse(await require('fs').promises.readFile(await (await saved).path(),'utf8'));
  expect(item.topology.slots.length).toBe(1024);
  expect(item.uploaded).toBe(3);
  await p.getByText('立即归档').click();
  await dialog.getByText('确认归档').click();
  await expect(p.getByRole('table',{name:'备份集目录'}).locator('tbody tr')).toHaveCount(2);
  await expect(p).toContainText('archive-2');
  await p.getByRole('button',{name:'重新校验',exact:true}).click();
  await dialog.getByText('确认核验').click();
  await expect(p).toContainText('已完成 · 核验');
  await expect(dr).not.toContainText('尚无独立回读证据');
});

test('备份默认关闭，显式授权的下载只指向当前集群',async({page})=>{
  let enabled=false;
  const row={id:'test-id',state:'done',created_at:100,files:[{group:2,sha256:'c'.repeat(64)}],topology:{groups:[],slots:[]}};
  await page.route('**/api/topom/rdb-analysis/backups/**',route=>route.fulfill({json:!enabled?{enabled:false,issue:'disabled'}:
    new URL(route.request().url()).pathname.endsWith('test-id')?row:{enabled:true,available:true,source:'directory',download:true,sets:[row]}}));
  await page.goto(real+'analysis');
  await page.getByRole('button',{name:'备份归档'}).click();
  const p=page.locator('backup-sets');
  await expect(p).toContainText('备份未启用');
  await expect(p.getByText('立即归档')).toBeDisabled();
  enabled=true;
  await p.getByText('刷新备份').click();
  await expect(p.getByRole('link',{name:'下载 RDB'})).toHaveAttribute('href',/^\/api\/topom\/rdb-analysis\/backups\/[a-f0-9]{32}\/test-id\/2\?forward=demo$/);
});

test('迁移只读预检不携带敏感回显，修改条件清除旧结论',async({page})=>{
  await page.goto(mock+'migration');
  await page.locator('page-header button').first().click();
  await page.locator('#migration-name').fill('verify');
  await page.locator('#migration-source-address').fill('read.test:6379');
  await page.locator('#migration-source-password').fill('not-for-display');
  const p=page.locator('migration-preflight');
  await p.getByText('只读预检').click();
  await expect(p).toContainText('预检通过');
  await expect(p).not.toContainText('not-for-display');
  await p.getByText('迁移命令清单').click();
  await p.getByLabel('按命令筛选').fill('rest');
  await expect(p.getByRole('table')).toContainText('RESTORE');
  await expect(p.getByRole('table')).not.toContainText('SET');
  await page.locator('#migration-source-address').fill('other.test:6379');
  await expect(p).not.toContainText('预检通过');
});

test('迁移逐键校验明确限速、容差与差异报告',async({page})=>{
  await page.goto(mock+'migration');
  await page.locator('tbody tr .table-link').first().click();
  const p=page.locator('migration-check');
  await p.getByText('查看校验结果').click();
  await expect(p).toContainText('尚未校验');
  await p.getByLabel('每秒键数').fill('250');
  await p.getByLabel('TTL 容差').fill('0');
  await p.getByText('开始只读校验').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('250 个键');
  await dialog.getByText('确认校验').click();
  await expect(p).toContainText('发现差异');
  await expect(p.getByRole('table',{name:'差异键报告'})).toContainText('cart:last');
  const saved=page.waitForEvent('download');
  await p.getByText('导出差异报告 JSON').click();
  const {result}=JSON.parse(await require('fs').promises.readFile(await (await saved).path(),'utf8'));
  expect(result.ttl_tolerance_ms).toBe(0);
  expect(result.different).toBe(2);
});

test('迁移重连选项限定拓扑，完成报告区分运行进度和切换确认', async({page})=>{
  await page.goto(mock+'migration');
  await page.locator('tbody tr .table-link').first().click();
  const p=page.locator('migration-report');
  await p.getByText('查看完成报告').click();
  await expect(p).toContainText('切换前人工检查');
  await expect(p).toContainText('待核对');
  const saved=page.waitForEvent('download');
  await p.getByText('导出完成报告 JSON').click();
  const r=JSON.parse(await require('fs').promises.readFile(await (await saved).path(),'utf8'));
  expect(r.checks.verification).toBe(false);
  expect(r.manual).toHaveLength(5);
  expect(r).not.toHaveProperty('reader');
  const receipt=await checkRecord(p,'observation','migration','校验通过');
  expect(receipt.facts['校验通过']).toBe(false);
  await page.reload();
  await page.locator('page-header button').first().click();
  await page.locator('summary').filter({hasText:/^高级选项$/}).click();
  const opt=page.locator('#migration-reconnect');
  await expect(opt).toHaveValue('number:0');
  await opt.selectOption({label:'2 次'});
  await page.locator('#migration-source-prefer-replica').check();
  await expect(opt).toBeDisabled();
  await page.locator('#migration-source-prefer-replica').uncheck();
  await expect(opt).toBeEnabled();
  await page.locator('#migration-mode').selectOption({index:1});
  await expect(opt).toHaveCount(0);
});

test('任务中心滚动升级按勾选顺序绑定清单且不提供重试',async({page})=>{
  await page.goto(mock+'tasks');
  const p=page.locator('tasks-page');
  await p.getByText('创建任务').click();
  await p.getByLabel('选择操作').selectOption({label:'Proxy 滚动升级'});
  await expect(p.getByText('预览任务')).toBeDisabled();
  await expect(p.getByLabel('失败重试次数')).toHaveCount(0);
  await p.getByText('检查升级条件').click();
  const rows=p.getByRole('table',{name:'逐台升级顺序'}).locator('tbody tr');
  await rows.nth(1).getByRole('checkbox').check();
  await rows.first().getByRole('checkbox').check();
  await expect(rows.nth(1).locator('td').first()).toHaveText('1');
  await expect(rows.first().locator('td').first()).toHaveText('2');
  await p.getByText('预览任务').click();
  const dialog=page.getByRole('alertdialog');
  const text=await dialog.innerText();
  const first=await rows.first().locator('td').nth(1).innerText();
  const second=await rows.nth(1).locator('td').nth(1).innerText();
  expect(text).toContain(first);
  expect(text).toContain(second);
  expect(text.indexOf(second)).toBeLessThan(text.indexOf(first));
  await expect(dialog).toContainText('SHA-256 '+'9'.repeat(64));
  const plan=await checkRecord(dialog,'plan','rollout','最低在线数','9'.repeat(40));
  expect(plan.facts['计划入口数']).toBe(2);
  await dialog.getByText('确认操作').click();
  await expect(p.getByRole('table',{name:'调度任务'})).toContainText('Proxy 滚动升级');
  await expect(p).toContainText('共 2 台');
  const receipt=await checkRecord(p,'observation','rollout','任务状态','9'.repeat(40));
  expect(receipt.facts['任务状态']).toBe('queued');
});

test('客户端会话展示独享连接配额和逐页明细', async ({page}) => {
  await page.goto(mock + 'diagnostics');
  await page.getByRole('button', {name: '客户端会话'}).click();
  const panel = page.locator('details').filter({hasText:'独享后端连接'}).first();
  await panel.locator('summary').click();
  await expect(panel).toContainText('单账号上限 64');
  await expect(panel).toContainText('单后端上限 128');
  const table = panel.getByRole('table', {name: '独享连接明细'});
  await expect(table).toContainText('跨 slot 查询');
  await expect(table).toContainText('10.20.1.1:6379');
  await page.getByRole('button', {name:'下一页',exact:true}).click();
  await expect(panel).toContainText('本页匹配 0');
  await expect(table).toHaveCount(0);
});

test('KibiKV 品牌资源、帮助及旧 Mock 书签在宽窄屏正常显示', async ({ page }) => {
  const bad = [];
  page.on('response', res => { if (res.status() >= 400) bad.push(res.url()); });
  await page.setViewportSize({width: 1440, height: 960});
  await page.goto(origin + '/?mock=1#/codis-demo/overview');
  await expect(page).toHaveTitle(/KibiKV Console/);
  await expect(page.locator('.overview-page')).toBeVisible();
  await expect(page.locator('#product-select option:checked')).toHaveText('kibikv-demo');
  await expect(page.locator('aside')).toHaveAccessibleName('KibiKV 集群导航');
  await expect(page.locator('.brand')).toHaveAccessibleName('KibiKV Console 总览');
  await expect(page.locator('.brand-copy img')).toHaveAttribute('alt', 'KibiKV');
  const icon = await page.evaluate(async () => {
    const response = await fetch(document.querySelector('link[rel=icon]').href);
    const bytes = new Uint8Array(await response.arrayBuffer());
    return [response.status, bytes[4], bytes[6], bytes[22], bytes[38]];
  });
  expect(icon).toEqual([200, 3, 16, 32, 48]);
  await page.getByRole('button', {name: '打开帮助'}).click();
  const info = page.getByRole('group', {name:'关于 KibiKV'});
  await expect(info).toContainText('1024 Slots. One Logical Database.');
  for (const locator of ['.brand-mark', '.brand-copy img', '.help-brand img']) {
    const img = page.locator(locator).first();
    await expect(img).toBeVisible();
    await expect.poll(() => img.evaluate(i => i.complete && i.naturalWidth > 0)).toBe(true);
  }
  await page.keyboard.press('Escape');
  await expect(info).toBeHidden();
  for (const width of [1440, 820, 390, 320]) {
    await page.setViewportSize({width, height: 840});
    await expect(page.locator('.brand-mark')).toBeVisible();
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  }
  expect(bad).toEqual([]);
});

test('真实集群保留原名和基于原名的签名', async ({ page }) => {
  const product = 'codis-demo';
  await page.route('**/list', route => route.fulfill({json:[product]}));
  await page.goto(origin + '/#/' + product + '/overview');
  await expect(page.locator('.overview-page')).toBeVisible();
  await expect(page.locator('#product-select option:checked')).toHaveText(product);
  const expected = require('crypto').createHash('sha256').update('Codis-XAuth-[' + product + ']').digest('hex').slice(0,32);
  const actual = await page.evaluate(product => genXAuth(product),product);
  expect(actual).toBe(expected);
});

test('slot 归属巡检区分本地索引与错分片，复核异步批次', async ({page}) => {
  await page.goto(mock+'slots');
  await page.getByRole('button',{name:'slot 归属巡检'}).click();
  const view=page.getByRole('region',{name:'slot 归属巡检'});
  const check=view.getByLabel('完整检查单组本地索引');
  await expect(check).toBeDisabled();
  await view.getByRole('button',{name:'开始巡检'}).click();
  await expect(view.getByText('slot 579 · 应属 Group 2 · 4 键')).toBeVisible();
  await expect(view.getByRole('button',{name:'取消异步批次'})).toBeDisabled();
  await view.getByLabel('Group 编号').fill('1');
  await check.check();
  await view.getByLabel('数据库编号').fill('1');
  await view.getByRole('button',{name:'开始巡检'}).click();
  await expect(view.locator('tbody tr')).toHaveCount(1);
  await expect(view.getByText('不属于所在分组的键 0',{exact:false})).toBeVisible();
  await view.getByRole('button',{name:'等待批次结束'}).click();
  await page.getByRole('button',{name:'确认等待'}).click();
  await expect(view.getByText('当前批次已结束，请重新巡检。')).toBeVisible();
});

test('Valkey 在线参数按从节点发布并回滚到原值',async({page})=>{
  await page.goto(mock+'parameters');
  await page.getByRole('tab',{name:'Valkey 在线参数'}).click();
  const p=page.locator('valkey-parameters'),dialog=page.getByRole('alertdialog');
  const nodes=p.getByRole('table',{name:'Valkey 运行值'});
  await p.getByLabel('引擎参数').selectOption({label:'hz'});
  await p.getByLabel('角色筛选').selectOption('replica');
  await expect(nodes).not.toContainText('6379');
  await p.getByLabel('新值').fill('16');
  await p.getByText('加入变更',{exact:true}).click();
  await p.getByText('预览引擎变更').click();
  await expect(p.getByRole('alert')).toContainText('请勾选');
  await nodes.getByRole('checkbox').check();
  await p.getByText('预览引擎变更').click();
  await expect(dialog).toContainText('20 → 16');
  await dialog.getByText('确认下发').click();
  await expect(p.getByRole('status')).toContainText('运行值均已确认');
  await expect(nodes.getByRole('row').nth(2)).toContainText('16');
  await nodes.getByRole('checkbox').nth(1).check();
  await p.getByText('引擎变更与回滚').click();
  await p.getByText('撤销第 1 批').click();
  await expect(dialog).toContainText('16 → 20');
  await dialog.getByText('确认下发').click();
  await expect(p.getByRole('status')).toContainText('#2');
  await expect(nodes.getByRole('row').nth(2)).toContainText('20');
});

test('Valkey 角色发布、绑定和频道规则',async({page})=>{
  await page.goto(mock+'security');
  const p=page.locator('#security-panel-acl');
  await p.getByText('新增角色',{exact:true}).click();
  await p.getByLabel('角色名称').fill('reader');
  await p.getByLabel('角色规则').fill('+get ~demo:*');
  await p.getByText('保存角色').click();
  await page.getByRole('alertdialog').getByText('确认角色变更').click();
  await expect(p.getByText('编辑角色')).toBeVisible();
  await p.getByRole('button',{name:'新增用户'}).first().click();
  await page.locator('#acl-user-name').fill('demo');
  await page.locator('#acl-user-password').fill('mock-only');
  await expect(page.locator('#acl-user-name')).toHaveValue('demo');
  await expect(page.locator('#acl-user-password')).toHaveValue('mock-only');
  await page.getByLabel('绑定角色 reader').check();
  await page.getByLabel('频道模式').fill('news:*');
  await page.getByText('加入频道规则').click();
  await expect(page.locator('#acl-user-rules')).toHaveValue('role=reader\n&news:*');
  await page.getByText('保存用户').click();
  await expect(p.getByText('成员 demo',{exact:true})).toBeVisible();
  await expect(p.getByText('删除角色',{exact:true})).toBeDisabled();
});

test('ACL 巡检查看脱敏拒绝记录并仅修复差异节点',async({page})=>{
  await page.goto(mock+'security');
  const p=page.locator('acl-inspection');
  await p.getByText('巡检 ACL').click();
  await expect(p.getByText('修复此节点')).toHaveCount(1);
  await p.getByText('拒绝日志',{exact:true}).nth(1).click();
  await expect(p).toContainText('channel · toplevel · 3 次');
  await p.getByText('修复此节点').click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('127.0.0.1:6380');
  await dialog.getByText('确认修复').click();
  await expect(p.getByRole('status')).toContainText('已回读核对');
  await expect(p.getByText('修复此节点')).toHaveCount(0);
});

test('内核诊断按节点查看事件历史、直方图与指标',async({page})=>{
  await page.goto(mock+'diagnostics');
  await page.getByRole('button',{name:'内核诊断'}).click();
  const p=page.locator('engine-diagnostics');
  await expect(p.getByRole('table',{name:'内核命令直方图'})).toContainText('100.00%');
  await p.getByRole('button',{name:'fork'}).click();
  await p.getByText('fork · 事件历史 (2)').click();
  await expect(p).toContainText('20 ms');
  await p.getByLabel('引擎节点').selectOption({index:1});
  await p.getByLabel('直方图命令').fill('set');
  await p.getByText('查询内核').click();
  await expect(p).toContainText('doctor · 权限不足');
  await expect(p).toContainText('set · 120 次');
  await p.getByLabel('筛选指标').fill('复制压缩');
  await expect(p.getByRole('table',{name:'内核指标'})).toContainText('repl_compression_saved_percent');
});

test('主动快照与单组 AOF 维护分开显示',async({page})=>{
  await page.goto(mock+'analysis');
  await page.getByRole('button',{name:'备份归档'}).click();
  const p=page.locator('backup-sets'),dialog=page.getByRole('alertdialog');
  await p.getByText('生成并归档全部组').click();
  await expect(dialog).toContainText('各组独立保存');
  await dialog.getByText('确认操作').click();
  await expect(p.getByRole('table',{name:'各分组的持久化结果'})).toContainText('2 → 3');
  await p.getByLabel('单组维护').selectOption({index:1});
  await p.getByText('重写 AOF',{exact:true}).click();
  await expect(dialog).toContainText('不生成备份集');
  await dialog.getByText('确认操作').click();
  await expect(p).toContainText('这是单组维护记录');
  await expect(p.getByRole('table',{name:'各分组的持久化结果'}).locator('tbody tr')).toHaveCount(1);
  await expect(p.getByText('重新校验')).toHaveCount(0);
});

test('隔离恢复绑定预检备份集和目标集群名',async({page})=>{
  await page.goto(mock+'analysis');
  await page.getByRole('button',{name:'备份归档'}).click();
  const p=page.getByRole('region',{name:'隔离恢复'}),id='b3170a1e-7320-47b2-bdca-620194d20427';
  await p.getByLabel('源备份集 ID').fill(id);
  await p.getByText('只读预检').click();
  await expect(p).toContainText('检查 3 / 3 组');
  const go=p.getByText('执行隔离恢复');
  await p.getByLabel('输入目标集群名确认').fill('source-demo');
  await expect(go).toBeDisabled();
  await p.getByLabel('输入目标集群名确认').fill('restore-demo');
  await p.getByLabel('源备份集 ID').fill('different');
  await expect(go).toBeDisabled();
  await p.getByLabel('源备份集 ID').fill(id);
  await go.click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText(id);
  await dialog.getByText('确认写入',{exact:true}).click();
  await expect(p).toContainText('回读 59');
  await expect(go).toHaveCount(0);
  const history=page.getByRole('region',{name:'灾备就绪度'});
  await history.locator('summary').click();
  await expect(history.getByRole('table',{name:'恢复执行记录'})).toContainText(id);
  await expect(history.getByRole('table',{name:'恢复执行记录'})).toContainText('59');
});

test('函数库核对主库和副本的摘要、分组发布和版本回滚',async({page})=>{
  await page.goto(mock+'parameters');
  await page.getByRole('tab',{name:'函数库'}).click();
  const p=page.locator('function-libraries'),d=page.getByRole('alertdialog');
  const coverage=p.getByRole('table',{name:'函数库覆盖'});
  await expect(coverage).toContainText('aaaaaaaaaaaa');
  await p.getByLabel('选择组 1').check();
  await p.getByLabel('Lua 源码').fill("#!lua name=shop\nredis.register_function('price',function()return 7 end)");
  await p.getByText('发布函数库',{exact:true}).click();
  await expect(d).toContainText('仅处理所选组');
  await d.getByText('确认发布',{exact:true}).click();
  await expect(p).toContainText('所选节点已确认 · #2');
  await expect(coverage).toContainText('bbbbbbbbbbbb');
  await expect(p.getByLabel('Lua 源码')).toHaveValue('');
  await p.getByLabel('全量发布',{exact:false}).check();
  await p.getByText('函数库版本历史').click();
  await p.getByText('回滚到 #1',{exact:true}).click();
  await expect(d).toContainText('同时更新新组默认目标');
  await d.getByText('确认回滚',{exact:true}).click();
  await expect(p).toContainText('所选节点已确认 · #3');
  await expect(coverage).not.toContainText('bbbbbbbbbbbb');
});

test('外连 TLS 核对客户端与服务端证书后单进程重载',async({page})=>{
  await page.goto(mock+'security');
  await page.getByRole('tab',{name:'TLS 证书'}).click();
  const p=page.locator('peer-tls-panel');
  await expect(p.getByRole('table',{name:'外连信任配置'})).toContainText('双向 TLS');
  await p.getByLabel('调用进程').selectOption({index:1});
  await expect(p).toContainText('镜像');
  await expect(p.getByText('重载这条链路')).toHaveCount(0);
  await p.getByText('验证Valkey 后端').click();
  const table=p.getByRole('table',{name:'对端握手结果'});
  await expect(table).toContainText('TLS 1.3');
  await expect(table).toContainText('即将到期 · 11 天');
  await p.getByText('重载这条链路').click();
  const d=page.getByRole('alertdialog');
  await expect(d).toContainText('Proxy ·');
  await d.getByText('确认重载',{exact:true}).click();
  await expect(p).toContainText('新连接使用当前证书');
  await expect(p.getByText('重载这条链路')).toHaveCount(0);
});

test('计划切换只发送预检票据并核对新主状态', async ({page})=>{
  const group={id:1,servers:[{server:'node-a:6379'},{server:'node-b:6379'}]};
  const calls=[];
  await page.route('**/topom?*',r=>r.fulfill({json:{stats:{group:{models:[group]}}}}));
  await page.route('**/api/topom/stats/**',r=>r.fulfill({json:{group:{models:[group]}}}));
  await page.route('**/api/topom/group/failover/**',r=>{
    const q=r.request().postDataJSON();
    calls.push(q);
    const info={group:1,mode:'direct',source:'node-a:6379',target:'node-b:6379',slots:12,proxies:2,replicas:1,offset:'1234'};
    if(q.action==='check')return r.fulfill({json:{...info,status:'ready',ticket:'random-ticket'}});
    if(q.action==='start'){
      group.promoting={state:'prepared',index:-1,planned:{...info,submitted:true,id:'current-id'}};
      return r.fulfill({json:{...info,status:'accepted',id:'current-id'}});
    }
    group.promoting={};
    group.servers.reverse();
    return r.fulfill({json:{...info,status:'switched'}});
  });
  await page.goto(real+'groups/1');
  await page.getByRole('button',{name:'计划切换检查'}).click();
  const dialog=page.getByRole('alertdialog');
  await expect(dialog).toContainText('node-b:6379');
  await expect(dialog).not.toContainText('random-ticket');
  const plan=await checkRecord(dialog,'plan','failover','影响 slot 数');
  expect(plan.facts['影响 slot 数']).toBe(12);
  await dialog.locator('.confirm-accept').click();
  const panel=page.locator('.planned-failover');
  await expect(panel).toContainText('当前切换待核对');
  await panel.getByRole('button',{name:'核对切换结果'}).click();
  await expect(panel).toContainText('路由已核对');
  const receipt=await checkRecord(panel,'observation','failover','切换结果');
  expect(receipt.facts['切换回执']).toBe('switched');
  expect(calls).toEqual([{group:1,action:'check',index:1},{group:1,action:'start',confirm:'FAILOVER',ticket:'random-ticket'},{group:1,action:'verify',id:'current-id'}]);
});

test('计划切换由 Sentinel 选举并支持保留原主库',async({page})=>{
  await page.goto(mock+'groups/1');
  const panel=page.locator('.planned-failover');
  await panel.getByRole('button',{name:'检查 Sentinel 协调切换'}).click();
  await expect(page.getByRole('alertdialog')).toContainText('由 Sentinel 选举');
  await page.locator('.confirm-accept').click();
  await panel.getByRole('button',{name:'核实并保留原主库'}).click();
  await page.locator('.confirm-accept').click();
  await expect(panel).toContainText('已核实原主库');
});

test('内核兼容性按组核对命令和配置差异',async({page})=>{
  await page.goto(mock+'groups');
  const view=page.locator('engine-capabilities');
  await view.getByRole('button',{name:'检查内核差异'}).click();
  await view.getByRole('button',{name:'开始检查'}).click();
  await expect(view).toContainText('基础准入');
  await expect(view).toContainText('449 / 450');
  await expect(view).toContainText('MSETEX');
  await expect(view).toContainText('hz');
  await view.getByRole('spinbutton').fill('1');
  await expect(view).not.toContainText('MSETEX');
  await view.getByRole('button',{name:'开始检查'}).click();
  await expect(view.locator('tbody tr')).toHaveCount(2);
  await expect(view).toContainText('10.20.1.20:6379');
  await expect(view).not.toContainText('MSETEX');
});

test('内核兼容性翻页绑定拓扑并保留失败提示',async({page})=>{
  const urls=[];
  await page.route('**/api/topom/group/capabilities/**',route=>{
    const u=new URL(route.request().url());
    urls.push(u.searchParams.get('topology'));
    return route.fulfill({json:{strict:true,expected:450,version:'9.2.2',databases:16,reference:'first:6379',reference_status:'ready',topology:urls.length===1?'current':'changed',
      next:32,nodes:[{address:'node:6379',group:1,index:1,version:'9.2.2',status:'incompatible',commands:450,arity:['MSETEX'],invalid_settings:['databases']}]}});
  });
  await page.goto(real+'groups');
  const view=page.locator('engine-capabilities');
  await view.getByRole('button',{name:'检查内核差异'}).click();
  await view.getByRole('button',{name:'开始检查'}).click();
  await expect(view).toContainText('严格准入已启用');
  await expect(view).toContainText('databases');
  await view.getByRole('button',{name:'下一页'}).click();
  await expect(view.getByRole('alert')).toContainText('拓扑已变化');
  await expect(view).not.toContainText('MSETEX');
  expect(urls).toEqual([null,'current']);
});

test('协调快照明确暂停影响并显示各主库的确认结果',async({page})=>{
  await page.goto(mock+'analysis');
  await page.getByRole('button',{name:'备份归档'}).click();
  const p=page.locator('backup-sets'),dialog=page.getByRole('alertdialog');
  await p.getByText('停写并协调快照').click();
  await expect(dialog).toContainText('暂停写入 3000 毫秒');
  await expect(dialog).toContainText('排空在途请求');
  await dialog.getByText('已排空写入，确认暂停').click();
  await expect(p).toContainText('共同暂停窗口已核对');
  const receipts=p.getByRole('table',{name:'各分组的持久化结果'});
  await expect(receipts.locator('tbody tr')).toHaveCount(3);
  await expect(receipts).toContainText('2980 ms');
});

test('外部迁移证书设置随手填端点发送，切回当前集群清除凭据', async ({ page }) => {
  const requests = [];
  const groups = [{group_id: 1, master: 'backend.test:6380', slots: [{start: 0, end: 1023}]}];
  await page.route('**/api/topom/data-migration/jobs/**', r => r.fulfill({json: []}));
  await page.route('**/api/topom/data-migration/topology/codis/**', r => r.fulfill({json: {groups, online: true, complete: true}}));
  await page.route('**/api/topom/data-migration/preflight/**', r => {
    requests.push(r.request().postDataJSON());
    return r.fulfill({json: {state: 'passed', source: {nodes: 1}, target: {nodes: 1}}});
  });
  await page.goto(real + 'migration');
  await page.locator('page-header button').first().click();
  await page.locator('#migration-name').fill('external');
  await page.locator('#migration-source-address').fill('source.test:6379');
  await page.locator('#migration-source-tls').check();
  await page.locator('#migration-target-scope-manual').check();
  await page.locator('#migration-target-shards').fill('other.test:6380 0-1023');
  await page.locator('#migration-target-username').fill('worker');
  await page.locator('#migration-target-password').fill('mock-only');
  await page.locator('#migration-target-tls').check();
  const check = page.locator('migration-preflight');
  await check.getByText('只读预检').click();
  await expect(check).toContainText('预检通过');
  expect(requests[0].target).toMatchObject({tls: true, codis_scope: 'manual', username: 'worker', password: 'mock-only'});
  expect(requests[0].source.tls).toBe(true);
  await expect(check).not.toContainText('mock-only');
  await page.locator('#migration-target-scope-current').check();
  await expect(page.locator('#migration-target-tls')).toHaveCount(0);
  await check.getByText('只读预检').click();
  await expect(check).toContainText('预检通过');
  expect(requests[1].target).toEqual({kind:'codis', codis_scope:'current', expected_groups:groups});
  await page.locator('#migration-target-scope-manual').check();
  await expect(page.locator('#migration-target-username')).toHaveValue('');
  await expect(page.locator('#migration-target-password')).toHaveValue('');
  await expect(page.locator('#migration-target-tls')).not.toBeChecked();
});

test('Mock 演练从健康基线跳转到各类故障，始终隔离线上接口',async({page})=>{
  test.setTimeout(60000);
  const calls=[];
  page.on('request',r=>{if(/^\/(api\/|list|topom)/.test(new URL(r.url()).pathname))calls.push(r.url());});
  await page.goto(mock+'overview');
  async function select(name,mode) {
    await page.getByRole('button',{name:'选择 Mock 演练场景'}).click();
    const menu=page.getByRole('navigation',{name:'演练场景'});
    await expect(menu.getByRole('button')).toHaveCount(10);
    await menu.getByRole('button',{name:new RegExp(name)}).click();
    await expect(page).toHaveURL(new RegExp('mock=1&scenario='+mode+'#'));
    await expect(page.getByRole('complementary',{name:'本次演练'})).toContainText(name);
  }
  await select('健康基线','healthy');
  const chain=page.locator('monitor-status');
  await expect(chain).toContainText('4 / 4');
  await expect(chain).toContainText('6 / 6');
  await expect(chain.getByRole('table',{name:'OTLP 导出状态'})).toContainText('metrics');
  await select('主库视图冲突','failover');
  await expect(page.locator('tbody [data-key="haState"]').first()).toHaveText('冲突');
  await select('入口失联','proxy-down');
  await expect(page.locator('tbody [data-key="status"]').first()).toHaveText('错误');
  await select('slot 迁移积压','rebalance');
  await expect(page.locator('button.slot-cell.is-migrating')).toHaveCount(8);
  await expect(page.locator('button.slot-cell.is-pending')).toHaveCount(12);
  await select('备份过期','backup-stale');
  await expect(page.locator('backup-sets')).toContainText('最旧快照已超过时效阈值');
  await select('迁移差异','migration-diff');
  await page.locator('tbody tr .table-link').first().click();
  await page.locator('migration-check').getByText('查看校验结果').click();
  await expect(page.locator('migration-check')).toContainText('发现差异');
  await expect(page.locator('migration-check')).toContainText('cart:ttl');
  await page.keyboard.press('Escape');
  await select('单个 slot 热点','hotspot');
  await expect(page.locator('traffic-panel')).toContainText('52,000');
  await select('副本积压','lag');
  await expect(page.locator('health-report')).toContainText('落后 64 MiB');
  await select('采样缺口','partial');
  await expect(chain).toContainText('覆盖不完整');
  expect(calls).toEqual([]);
});

test('监控链路、子页帮助、脱敏预览和下载内容一致',async({page})=>{
  await page.goto(mock+'overview/monitor');
  await expect(page.locator('monitor-status')).toContainText('1 / 2');
  await page.getByRole('button',{name:'打开帮助'}).click();
  await expect(page.locator('.guide-context')).toContainText('当前页面 · 监控链路');
  await page.keyboard.press('Escape');
  await page.getByText('查看健康诊断报告').click();
  await expect(page).toHaveURL(/diagnostics\/report/);
  const p=page.locator('health-report');
  await p.getByText('预览脱敏诊断包').click();
  const preview=await p.locator('.report-preview').textContent();
  const data=JSON.parse(preview);
  expect(data.mock).toBe(true);
  expect(data.signals.metrics.attempts).toBe(120);
  expect(data.coverage.proxies).toBe(2);
  expect(preview).not.toMatch(/kibikv-demo|10\.0\.0|memory_pressure|d234acb|10\.20|secret|token/);
  const download=page.waitForEvent('download');
  await p.getByText('下载脱敏 JSON').click();
  expect(require('fs').readFileSync(await (await download).path(),'utf8')).toBe(preview);
  await page.locator('#product-select').selectOption({label:'kibikv-order'});
  await expect(page.locator('.report-preview')).toHaveCount(0);
  await page.goto(real+'overview');
  await expect(page.getByRole('button',{name:'选择 Mock 演练场景'})).toHaveCount(0);
  await expect(page.locator('mock-walkthrough')).toHaveCount(0);
});

test('告警携带处置依据并能跳到关联资源',async({page})=>{
  await page.goto(mock+'overview/alerts');
  const g=page.locator('alert-guide').first();
  await g.locator('summary').click();
  await expect(g).toContainText('持续 120 秒');
  await g.getByText('查看关联页面').click();
  await expect(page).toHaveURL(/\/groups\/1$/);
  await expect(page.locator('group-detail-page')).toBeVisible();
});

test('监控刷新失败保留快照，配置子路径的手册链接只携带主题',async({page})=>{
  let attempts=0;
  await page.route('**/topom?*',r=>r.fulfill({json:{version:'test 1.0',config:{docs_base_url:'https://docs.example.invalid/kibi/v1/'},stats:{}}}));
  await page.route('**/api/topom/stats/**',r=>r.fulfill({json:{}}));
  await page.route('**/api/topom/diagnostics/report/**',r=>{
    attempts++;
    if(attempts===2)return r.fulfill({status:503,json:{Cause:'unavailable'}});
    if(attempts===3)return r.fulfill({json:{at:1800000010,coverage:{proxies:4}}});
    return r.fulfill({json:{at:1800000000,coverage:{proxies:3,proxy_samples:attempts===1?2:3,servers:2,server_samples:2,groups:1,primary_samples:1,assigned:1024,fresh_seconds:10}}});
  });
  await page.goto(real+'overview/monitor');
  await page.getByRole('button',{name:'暂停自动刷新'}).click();
  const chain=page.locator('monitor-status');
  await expect(chain).toContainText('2 / 3');
  await expect(chain).toContainText('当前版本未返回链路详情');
  await page.getByRole('button',{name:'手动刷新'}).click();
  await expect(chain).toContainText('保留上次结果');
  await expect(chain).toContainText('2 / 3');
  await chain.getByRole('button',{name:'刷新链路'}).click();
  await expect(chain).toContainText('未取得有效的采样时间或覆盖数据');
  await expect(chain).toContainText('2 / 3');
  await chain.getByRole('button',{name:'刷新链路'}).click();
  await expect(chain).toContainText('3 / 3');
  await expect(chain).not.toContainText('保留上次结果');
  await page.getByRole('button',{name:'打开帮助'}).click();
  await expect(page.locator('.guide-context a').first()).toHaveAttribute('href','https://docs.example.invalid/kibi/v1/docs/monitoring/coverage/');
  await page.keyboard.press('Escape');
  await page.getByRole('button',{name:'实时概览'}).click();
  await expect(page).toHaveURL(/\/overview$/);
  await page.goBack();
  await expect(chain).toContainText('3 / 3');
});

test('诊断和备份子页链接可重开，演练窄屏不撑宽页面',async({page})=>{
  await page.setViewportSize({width:390,height:844});
  await page.goto(mock+'diagnostics');
  await page.getByRole('button',{name:'健康诊断报告'}).click();
  await expect(page).toHaveURL(/\/diagnostics\/report$/);
  await page.reload();
  await expect(page.locator('health-report')).toContainText('主库内存');
  await page.goto(mock+'analysis');
  await page.getByRole('button',{name:'备份归档'}).click();
  await expect(page).toHaveURL(/\/analysis\/backup$/);
  await page.reload();
  await expect(page.locator('backup-sets')).toContainText('灾备就绪度');
  await page.getByRole('button',{name:'选择 Mock 演练场景'}).click();
  await page.getByRole('navigation',{name:'演练场景'}).getByRole('button',{name:/备份过期/}).click();
  await expect(page.locator('backup-sets')).toContainText('最旧快照已超过时效阈值');
  expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('脱敏诊断包只允许固定状态和标量，拒绝嵌套值和自由文本',async({page})=>{
  await page.route('**/topom?*',r=>r.fulfill({json:{stats:{},version:'test @'+'a'.repeat(40)}}));
  await page.route('**/api/topom/stats/**',r=>r.fulfill({json:{}}));
  await page.route('**/api/topom/diagnostics/report/**',r=>r.fulfill({json:{
    product:'demo',at:1800000000,totals:{warning:2},findings:[],
    coverage:{snapshot_state:'stale',proxies:2,proxy_samples:{reason:'private-marker'}},
    monitor:{period_seconds:15,history:false,storage_error:true,features:{audit:'private-marker',pitr:false},
      metrics:{qps:[123],memory_percent:17},events:{offline:1,'private-marker':4},
      alerts:{status:'storage_error',delivery:'private-marker',firing:3},
      signals:{metrics:{attempts:30,dropped:'private-marker'},'private-marker':{attempts:1}}}
  }}));
  await page.goto(real+'diagnostics/report');
  const p=page.locator('health-report');
  await p.getByText('预览脱敏诊断包').click();
  const raw=await p.locator('.report-preview').textContent();
  const data=JSON.parse(raw);
  expect(raw).not.toContain('private-marker');
  expect(data.coverage).toEqual({proxies:2,snapshot_state:'stale'});
  expect(data.collection).toEqual({period_seconds:15,history:false,storage_error:true});
  expect(data.features).toEqual({pitr:false});
  expect(data.indicators).toEqual({memory_percent:17});
  expect(data.events).toEqual({offline:1});
  expect(data.alerts).toEqual({firing:3,status:'storage_error'});
  expect(data.signals).toEqual({metrics:{attempts:30}});
});

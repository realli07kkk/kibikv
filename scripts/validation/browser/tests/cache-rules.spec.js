'use strict';

const { test, expect } = require('@playwright/test');
const { api, loadContext, openConsole, redisCli, SERVER_ONLY_SKIP } = require('./helpers');

test('从热点候选验证键并灰度启用和撤销缓存 @serverOnly', async ({ page, request }) => {
  const ctx = loadContext();
  test.skip(ctx.remote || !ctx.cluster?.proxies?.length, SERVER_ONLY_SKIP);
  const proxy = ctx.cluster.proxies[0].addr;
  const cache = `/api/topom/proxy/cache-rules/${ctx.xauth}`;
  const traffic = `/api/topom/diagnostics/traffic/${ctx.xauth}`;
  const key = 'lease:{vip}:' + Date.now();
  const read = async () => (await api(request, 'GET', cache)).data;
  const exec = (address, ...args) => redisCli(ctx, address, '-n', '1', ...args);
  const clear = {sample_every: 0, seconds: 0};
  let id;
  try {
    expect(exec(proxy, 'SET', key, 'alpha')).toBe('OK');
    await api(request, 'PUT', traffic, {sample_every: 1, seconds: 240});
    for (let i = 0; i < 5; i++) { expect(exec(proxy, 'GET', key)).toBe('alpha'); }
    await openConsole(page, '/diagnostics');
    await page.getByRole('button', {name: '热点与流量'}).click();
    await page.getByRole('button', {name: '可评估短缓存'}).click();
    const panel = page.locator('cache-rules-panel');
    await expect(panel).toContainText('来自热点候选');
    await expect(panel.locator('#cache-db')).toHaveValue('1');
    const target = (await read()).proxies.find(p => p.address === proxy);
    await panel.locator('#cache-target').selectOption({label: target.address});
    const add = panel.getByRole('button', {name: '启用限时缓存'});
    await panel.locator('#cache-key').fill(key + '-typo');
    await expect(add).toBeDisabled();
    await panel.locator('#cache-accept').check();
    await add.click();
    await expect(panel.getByRole('alert')).toContainText('key does not match');
    await expect(panel.locator('#cache-key')).toHaveValue('');
    await panel.locator('#cache-encoding').selectOption('base64');
    await panel.locator('#cache-key').fill(Buffer.from(key).toString('base64'));
    await panel.locator('#cache-ttl').fill('1500');
    await panel.locator('#cache-accept').check();
    await add.click();
    await expect(panel).toContainText('已确认 1 / 1');
    const view = await read();
    const active = view.proxies.flatMap(p => p.rules || []);
    expect(active).toHaveLength(1);
    id = active[0].id;
    expect(active[0]).toMatchObject({db: 1, slot: 34, ttl_ms: 1500, status: 'active'});
    expect(JSON.stringify(view)).not.toContain(key);
    expect(JSON.stringify(view)).not.toContain(Buffer.from(key).toString('base64'));
    expect(exec(proxy, 'GET', key)).toBe('alpha');
    expect(exec(proxy, 'GET', key)).toBe('alpha');
    expect(exec(proxy, 'MGET', key, key)).toBe('alpha\nalpha');
    expect(exec(proxy, 'SET', key, 'beta')).toBe('OK');
    expect(exec(proxy, 'GET', key)).toBe('beta');
    await panel.getByRole('button', { name: '刷新规则' }).click();
    const counters = panel.getByRole('table', { name: '规则命中效果' });
    await expect(counters).toContainText('3 / 2');
    await expect(counters).toContainText('2 / 1 / 0');
    await panel.getByRole('button', { name: '撤销此节点' }).click();
    await expect(panel).toContainText('当前没有生效中的临时规则');
    await panel.getByLabel('包含已结束的规则').check();
    await expect(counters).toContainText('已撤销');
    expect((await read()).proxies.flatMap(p => p.rules || [])).toHaveLength(0);
  } finally {
    const state = await read();
    if (id) {
      await api(request, 'PUT', cache, {operation: 'revoke', id, db: 1, expected_revision: state.revision, target: 'all', accept_stale: false});
    }
    await api(request, 'PUT', traffic, clear);
    exec(proxy, 'DEL', key);
  }
});

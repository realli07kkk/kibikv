'use strict';

const { test, expect } = require('@playwright/test');
const { api, loadContext, openFE, redisCli, SERVER_ONLY_SKIP } = require('./helpers');

test('在线诊断按 Proxy 收集延迟，隐藏命令参数，停止时清空 @serverOnly', async ({ page, request }) => {
  const ctx = loadContext();
  test.skip(ctx.remote || !ctx.cluster?.proxies?.length, SERVER_ONLY_SKIP);
  const path = `/api/topom/diagnostics/latency/${ctx.xauth}`;
  const clear = { sample_every: 0, slow_us: 0, seconds: 0 };
  await api(request, 'PUT', path, clear);
  try {
    await openFE(page, '/diagnostics');
    const panel = page.locator('latency-panel');
    await expect(panel).toContainText('关闭');
    await panel.locator('#latency-rate').fill('1');
    await panel.locator('#latency-threshold').fill('1');
    await panel.getByRole('button', { name: '开始采样' }).click();
    await expect(panel.getByRole('button', { name: '重新采样' })).toBeEnabled();
    const secret = 'diagnostics-private-argument';
    for (const proxy of ctx.cluster.proxies) {
      redisCli(ctx, proxy.addr, 'GET', secret);
    }
    await panel.getByRole('button', { name: '刷新诊断' }).click();
    const table = panel.getByRole('table', { name: '慢请求' });
    await expect(table).toContainText('GET');
    await expect(panel).not.toContainText(secret);
    const { data } = await api(request, 'GET', path);
    expect(data.active).toBe(ctx.cluster.proxies.length);
    expect(data.comparable).toBe(true);
    expect(Object.keys(data.groups).some(name => name.startsWith('Group '))).toBe(true);
    expect(data.commands.GET.samples).toBeGreaterThanOrEqual(data.active);
    expect(data.stages.roundtrip.samples).toBeGreaterThanOrEqual(data.active);
    expect(data.engines.some(n => n.execution?.GET)).toBe(true);
    expect(JSON.stringify(data)).not.toContain(secret);
    await panel.getByLabel('延迟分组').selectOption('commands');
    await expect(panel.getByRole('table', { name: '延迟分布' })).toContainText('GET');
    await panel.getByRole('button', { name: '停止并清空' }).click();
    await expect(table).toHaveCount(0);
    await expect(panel.getByRole('button', { name: '开始采样' })).toBeEnabled();
    expect((await api(request, 'GET', path)).data.active).toBe(0);
  } finally {
    await api(request, 'PUT', path, clear);
  }
});

'use strict';

const brandEnv = require('../env');

const { test, expect } = require('@playwright/test');
const { api, loadContext, openConsole, redisCli, SERVER_ONLY_SKIP } = require('./helpers');

test('在线诊断按 Proxy 收集延迟，隐藏命令参数，停止时清空 @serverOnly', async ({ page, request }) => {
  const ctx = loadContext();
  test.skip(ctx.remote || !ctx.cluster?.proxies?.length, SERVER_ONLY_SKIP);
  const path = `/api/topom/diagnostics/latency/${ctx.xauth}`;
  const clear = { sample_every: 0, slow_us: 0, seconds: 0 };
  await api(request, 'PUT', path, clear);
  try {
    await openConsole(page, '/diagnostics');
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

// 一次连接用 QUIT 收尾，保留二进制键和值的实际字节。
async function batch(addr, commands) {
  const net = require('node:net');
  const { splitAddr } = require('./helpers');
  const chunks = [];
  for (const args of [...commands, ['QUIT']]) {
    chunks.push(Buffer.from(`*${args.length}\r\n`));
    for (const arg of args) {
      const data = Buffer.from(arg);
      chunks.push(Buffer.from(`$${data.length}\r\n`), data, Buffer.from('\r\n'));
    }
  }
  const socket = net.createConnection(splitAddr(addr));
  socket.setTimeout(10000, () => socket.destroy(new Error('traffic pipeline timeout')));
  socket.write(Buffer.concat(chunks));
  const output = [];
  for await (const buf of socket) { output.push(buf); }
  const response = Buffer.concat(output).toString();
  expect(response).not.toMatch(/(^|\r\n)-(ERR|NOAUTH|NOPERM)/);
  expect(response.endsWith('+OK\r\n')).toBe(true);
}

test('热点诊断分开统计客户端、slot 与后端，支持二进制键和读写归因 @serverOnly', async ({ page, request }) => {
  const ctx = loadContext();
  test.skip(ctx.remote || !ctx.cluster?.proxies?.length, SERVER_ONLY_SKIP);
  const path = `/api/topom/diagnostics/traffic/${ctx.xauth}`;
  const proxies = ctx.cluster.proxies.map(p => p.addr);
  const masters = ctx.cluster.groups.map(g => g.servers[0].addr);
  const config = ['hotkeys-top-k', 'hotkeys-sampling-percentage', 'hotkeys-window-seconds'];
  const original = masters.map(addr => config.map(k => redisCli(ctx, addr, 'CONFIG', 'GET', k).split('\n')[1]));
  const clear = { sample_every: 0, seconds: 0 };
  const prefix = 'diag-' + Date.now();
  const key = Buffer.concat([Buffer.from(prefix + '{vip}'), Buffer.from([0, 255])]);
  const [big, negative, writes] = ['-big', '-negative', '-writes'].map(k => prefix + k);
  const select = ['SELECT', '1'];
  try {
    await api(request, 'PUT', path, clear);
    for (const addr of masters) {
      expect(redisCli(ctx, addr, 'CONFIG', 'SET', config[0], '32', config[1], '100', config[2], '2')).toBe('OK');
    }
    await batch(proxies[0], [select, ['SET', key, 'value'], ['SET', big, Buffer.alloc(100000, 97)]]);
    await openConsole(page, '/diagnostics');
    await page.getByRole('button', { name: '热点与流量' }).click();
    const panel = page.locator('traffic-panel');
    await panel.locator('#hot-rate').fill('1');
    await panel.getByRole('button', { name: '开始采集' }).click();
    await expect(panel.getByRole('button', { name: '重新采集' })).toBeEnabled();
    for (const addr of proxies) {
      await batch(addr, [select, ...Array(110).fill(['GET', key]), ...Array(20).fill(['GET', negative]),
        ...Array(9).fill(['INCR', writes]), ['GET', big], ['MGET', key, negative]]);
    }
    const { data } = await api(request, 'GET', path);
    const n = proxies.length;
    expect(data.totals).toMatchObject({ requests: n * 141, reads: n * 133, writes: n * 9, nil_reads: n * 21, sampled: n * 142 });
    expect(data.active).toBe(n);
    expect(data.comparable).toBe(true);
    expect(data.slots.length).toBe(1024);
    expect(data.keys.map(k => k.suggestion).sort()).toEqual(['cache_candidate', 'large_reply', 'negative', 'split_writes']);
    const entry = data.keys.find(k => k.suggestion === 'cache_candidate');
    expect(entry).toMatchObject({ db: 1, slot: 34, reads: 111 * n });
    expect(JSON.stringify(data)).not.toContain(prefix);
    await expect.poll(async () => {
      const snapshot = (await api(request, 'GET', path)).data;
      return snapshot.nodes.some(node => node.keys?.some(k => k.db === 1 && k.slot === 34 && k.id === entry.id));
    }, { timeout: 7000, intervals: [100, 200, 350] }).toBe(true);
    await panel.getByRole('button', { name: '刷新热点' }).click();
    const rows = panel.getByRole('table', { name: '热键候选' }).locator('tbody tr');
    await expect(rows).toHaveCount(4);
    await expect(panel).toContainText('排查重复回源');
    await expect(panel).toContainText('大回复，检查并发');
    if (brandEnv('DIAG_SCREENSHOT')) {
      await page.screenshot({path: brandEnv('DIAG_SCREENSHOT'), fullPage: true});
    }
    await panel.getByLabel('热力指标').selectOption({ label: '流量' });
    await panel.getByLabel('slot', {exact: true}).fill('34');
    await expect(rows).toHaveCount(1);
    await expect(rows.first()).toContainText('可评估短缓存');
    await panel.locator('canvas').press('Escape');
    await expect(rows).toHaveCount(4);
    await panel.getByRole('button', { name: '停止并清空' }).click();
    await expect(rows).toHaveCount(0);
    await expect(panel.getByRole('button', { name: '开始采集' })).toBeEnabled();
  } finally {
    await api(request, 'PUT', path, clear);
    masters.forEach((addr, i) => {
      redisCli(ctx, addr, 'CONFIG', 'SET', ...config.flatMap((k, j) => [k, original[i][j]]));
    });
    await batch(proxies[0], [select, ['DEL', key, big, writes]]);
  }
});

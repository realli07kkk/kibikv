'use strict';

const { test, expect } = require('@playwright/test');
const brandEnv = require('../env');
const { capturePageErrors, loadContext, openConsole } = require('./helpers');

test.describe.configure({ mode: 'serial' });

const PAGES = [
  {
    name: 'overview',
    hash: '',
    container: '.overview-page',
    readyText: '资源健康',
  },
  {
    name: 'security',
    hash: '/security',
    container: '.security-page',
    readyText: 'ACL 用户',
  },
  {
    name: 'analysis',
    hash: '/analysis',
    container: '.analysis-page',
    readyText: '还没有 RDB 分析任务',
  },
  {
    name: 'recovery',
    hash: '/recovery',
    container: '.recovery-page',
    readyText: '任务摘要',
  },
  {
    name: 'migration',
    hash: '/migration',
    container: '.migration-page',
    readyText: '数据迁移',
  },
];

for (const pageDef of PAGES) {
  test(`Console smoke: ${pageDef.name} page loads without console or HTTP errors`, async ({ page }) => {
    const ctx = loadContext();
    const captured = capturePageErrors(page);
    try {
      await openConsole(page, pageDef.hash);

      const container = page.locator(pageDef.container);
      await expect(container).toBeVisible();
      const expectPitr = ctx.cluster?.features?.pitr ?? (brandEnv('EXPECT_PITR') !== '0');
      if (pageDef.name === 'recovery' && !expectPitr) {
        await expect(container).toContainText('PITR 未启用');
        await expect(container.getByRole('button', { name: '新建闪回任务' })).toBeDisabled();
      } else {
        await expect(container).toContainText(pageDef.readyText);
      }

      const expectedHash = pageDef.hash
        ? `#/${ctx.product}${pageDef.hash}`
        : `#/${ctx.product}`;
      expect(new URL(page.url()).hash).toBe(expectedHash);

      // Allow the page's background requests (cluster stats, ACL/qps list,
      // PITR job list) to settle before asserting the error collectors.
      await page.waitForTimeout(1000);

      expect(captured.errors, 'console errors / page errors').toEqual([]);
      expect(captured.badResponses, 'HTTP responses with status >= 400').toEqual([]);
    } finally {
      captured.detach();
    }
  });
}

'use strict';

const brandEnv = require('./env');

const path = require('path');
const { defineConfig, devices } = require('@playwright/test');

// CLI 的 --reporter=list,json 会替换下方 reporter 列表。JSON 报告优先使用
// PLAYWRIGHT_JSON_OUTPUT_NAME，未指定时也写入文件，避免混入标准输出。
// 远端执行的证据路径见 doc/validation/linux_validation_sop_zh.md。
process.env.PLAYWRIGHT_JSON_OUTPUT_NAME = process.env.PLAYWRIGHT_JSON_OUTPUT_NAME ||
      path.join(__dirname, 'test-results', 'results.json');

module.exports = defineConfig({
  testDir: './tests',
  // All specs drive one live KibiKV cluster; running them in parallel would let
  // ACL/QPS/PITR/RDB mutations race each other.
  workers: 1,
  timeout: 90 * 1000,
  expect: {
    timeout: 15 * 1000,
  },
  retries: 0,
  reporter: [
    ['list'],
    ['json', { outputFile: 'test-results/results.json' }],
  ],
  use: {
    baseURL: brandEnv('CONSOLE_URL') || 'http://127.0.0.1:8080',
    // 远端验收要求浏览器直连。Chromium 可能忽略终端的 NO_PROXY 并采用系统代理。
    launchOptions: brandEnv('REMOTE') === '1' ? { args: ['--no-proxy-server'] } : {},
    headless: true,
    trace: 'off',
  },
  projects: [
    {
      name: 'chromium',
      use: {
        ...devices['Desktop Chrome'],
        headless: true,
      },
    },
  ],
});

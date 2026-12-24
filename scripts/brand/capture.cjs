#!/usr/bin/env node
'use strict';

// 在临时目录运行构建好的 Console。登录和 Mock 分别启动，两个实例均不连接任何 Core。
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const net = require('node:net');
const { once } = require('node:events');
const { createHash, X509Certificate, randomBytes } = require('node:crypto');
const { execFileSync, spawn } = require('node:child_process');
const { createRequire } = require('node:module');
const fromBrowser = createRequire(path.resolve(__dirname, '../validation/browser/package.json'));
const { chromium, expect } = fromBrowser('@playwright/test');
const root = path.resolve(__dirname, '../..');
const binary = path.resolve(process.argv[2] || path.join(root, 'bin/kibikv-console'));
const output = path.resolve(process.argv[3] || path.join(root, 'doc/pictures'));
const desktop = {width: 1440, height: 980};
const mobile = {width: 390, height: 844};
const loopback = '127.0.0.1';

async function withConsole(browser, cwd, tls, run) {
    const socket = net.createServer().listen(0, loopback);
    await once(socket, 'listening');
    const addr = loopback + ':' + socket.address().port;
    socket.close();
    await once(socket, 'close');
    const url = (tls ? 'https://' : 'http://') + addr;
    const args = ['--listen=' + addr, '--core-list=clusters.json'];
    if (tls) args.push('--console-auth-dir=auth', '--tls-cert-file=cert.pem', '--tls-key-file=key.pem');
    const child = spawn(binary, args, {cwd, env:{PATH: process.env.PATH}, stdio: 'inherit'});
    const exit = once(child, 'exit');
    const errors = [];
    let context;
    try {
        context = await browser.newContext({viewport: desktop, locale: 'zh-CN'});
        await expect.poll(async () => {
            if (child.exitCode !== null) throw Error('Console 启动失败');
            return context.request.get(url, {timeout: 500, ignoreHTTPSErrors: tls}).then(res => res.status(), () => 0);
        }).toBe(200);
        const page = await context.newPage();
        await page.route('**/*', route => {
            const request = route.request().url();
            if (new URL(request).origin === url) return route.continue();
            errors.push('意外外部请求 ' + request);
            return route.abort();
        });
        page.setDefaultTimeout(8000);
        page.on('pageerror', e => errors.push(e.message));
        page.on('console', msg => { if (msg.type() === 'error') errors.push(msg.text()); });
        page.on('response', r => { if (r.status() >= 400) errors.push(r.status() + ' ' + r.url()); });
        await page.goto(url + (tls ? '/' : '/?mock=1#/kibikv-demo/overview'));
        const icon = await page.locator('link[rel=icon]').getAttribute('href');
        for (const href of [icon, '/favicon.ico']) {
            const res = await context.request.get(new URL(href, url).href, {ignoreHTTPSErrors: tls});
            expect(res.status()).toBe(200);
            expect((await res.body()).equals(fs.readFileSync(path.join(root, 'assets/brand/favicon.ico')))).toBe(true);
        }
        await page.evaluate(async () => {
            const img = new Image();
            img.src = document.querySelector('link[rel=icon]').href;
            await img.decode();
        });
        const snap = async name => {
            await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
            await page.screenshot({path: path.join(output, 'console-' + name + '.png'), animations:'disabled'});
        };
        await run(page, snap);
        expect(errors).toEqual([]);
    } finally {
        child.kill('SIGTERM');
        if (context) await context.close();
        await exit;
    }
}

async function main() {
    fs.accessSync(binary, fs.constants.X_OK);
    let browser;
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'kibikv-preview-'));
    try {
        fs.writeFileSync(path.join(cwd, 'clusters.json'), '[]');
        const password = randomBytes(24).toString('hex');
        execFileSync(binary, ['--init-console=auth'], {cwd, input:password + '\n'});
        execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
            '-subj', '/CN=localhost', '-keyout', 'key.pem', '-out', 'cert.pem'], {cwd, stdio: 'pipe'});
        // 浏览器仅信任本次生成的自签公钥，独立的 API 测试客户端仅访问本机。
        const cert = new X509Certificate(fs.readFileSync(path.join(cwd, 'cert.pem')));
        const key = cert.publicKey.export({type:'spki', format:'der'});
        const pin = createHash('sha256').update(key).digest('base64');
        browser = await chromium.launch({args: ['--ignore-certificate-errors-spki-list=' + pin]});
        await withConsole(browser, cwd, true, async (page, snap) => {
            await expect(page).toHaveTitle('登录 · KibiKV Console');
            await expect(page.locator('.brand svg')).toBeVisible();
            await page.setViewportSize({width: 800, height: 610});
            await snap('login');
            await page.setViewportSize({width: 320, height: 640});
            expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(320);
            await page.locator('#user').fill('admin');
            await page.locator('#password').fill(password);
            await page.getByRole('button', {name:'登录'}).click();
            await expect(page.locator('.brand-mark')).toBeVisible();
            await expect(page.locator('body')).toContainText('还没有可管理的集群');
        });
        await withConsole(browser, cwd, false, async (page, snap) => {
            await expect(page).toHaveTitle(/^KibiKV Console/);
            await expect(page.locator('.overview-page .metric-card').first()).toBeVisible();
            await page.getByRole('button', {name:'历史监控'}).click();
            const history = page.locator('history-panel');
            await history.getByLabel('资源类型').selectOption({label:'Proxy'});
            await history.getByLabel('同期比较').selectOption('week');
            await history.getByLabel('查询范围').selectOption('7d');
            await history.getByText('查询趋势').click();
            await expect(history.locator('.trend-chart__canvas svg path[fill="none"][stroke-linejoin="bevel"]')).toHaveCount(4);
            await page.mouse.move(0, 0);
            await page.waitForTimeout(800);
            await snap('overview');
            for (const name of ['proxies', 'slots', 'groups', 'sentinels']) {
                await page.goto(page.url().split('#')[0] + '#/kibikv-demo/' + name);
                const target = name === 'slots' ? 'button.slot-cell' : 'tbody tr';
                await expect(page.locator(name + '-page ' + target).first()).toBeVisible();
                await page.waitForTimeout(700);
                await snap(name);
                if (name === 'proxies') {
                    await page.setViewportSize(mobile);
                    await page.waitForTimeout(400);
                    await snap('mobile');
                    await page.setViewportSize(desktop);
                }
            }
            await page.getByRole('button', {name:'打开帮助'}).click();
            await expect(page.getByRole('group', {name:'关于 KibiKV'})).toBeVisible();
            await expect(page.locator('.help-brand img')).toBeVisible();
        });
        console.log('登录、Mock、帮助、图标、静态资源及浏览器错误检查通过。截图目录', output);
    } finally {
        if (browser) await browser.close();
        fs.rmSync(cwd, {recursive:true, force:true});
    }
}

main().catch(err => { console.error(err); process.exitCode = 1; });

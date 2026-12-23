#!/usr/bin/env node
'use strict';

// 仅设计维护者需要 Playwright。正常编译直接使用已提交的资源。
const fs = require('node:fs');
const path = require('node:path');
const { createRequire } = require('node:module');
const fromBrowser = createRequire(path.resolve(__dirname, '../validation/browser/package.json'));
const { chromium } = fromBrowser('@playwright/test');
const brand = path.resolve(__dirname, '../../assets/brand');
const fe = path.resolve(__dirname, '../../cmd/fe/assets');
const read = name => fs.readFileSync(path.join(brand, name), 'utf8');
const write = (name, data) => fs.writeFileSync(path.join(brand, name), data);
const inner = svg => svg.slice(svg.indexOf('>') + 1, svg.lastIndexOf('</svg>')).trimEnd();
const ink = '#152B3B';
const snow = '#F0F6FC';
const icon = read('icon.svg');
const type = read('wordmark.svg');

function lockup(color, adaptive = false) {
    const css = adaptive ? '  <style>@media (prefers-color-scheme:dark){.word{fill:' + snow + '}}</style>\n' : '';
    const glyphs = inner(type).replaceAll('\n', '\n  ');
    return '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 280 64" role="img" aria-label="KibiKV">\n' +
        css + inner(icon).replace(/^\n/, '') + '\n  <g class="word" transform="translate(74)" fill="' +
        color + '">' + glyphs + '\n  </g>\n</svg>\n';
}

// 写入传统 32 位 DIB 及按四字节对齐的 AND 掩码，兼容不识别内嵌 PNG 的图标读取器。
function dib(size, rgba) {
    const row = Math.ceil(size / 32) * 4;
    const bytes = size * size * 4;
    const data = Buffer.alloc(40 + bytes + size * row);
    data.writeUInt32LE(40, 0);
    data.writeInt32LE(size, 4);
    data.writeInt32LE(2 * size, 8);
    data.writeUInt16LE(1, 12);
    data.writeUInt16LE(32, 14);
    data.writeUInt32LE(bytes, 20);
    for (let y = 0; y < size; y++) {
        for (let x = 0; x < size; x++) {
            const from = ((size - y - 1) * size + x) * 4;
            const to = 40 + (y * size + x) * 4;
            data[to] = rgba[from + 2];
            data[to + 1] = rgba[from + 1];
            data[to + 2] = rgba[from];
            data[to + 3] = rgba[from + 3];
            if (!rgba[from + 3]) data[40 + bytes + y * row + (x >> 3)] |= 128 >> (x % 8);
        }
    }
    return data;
}

function ico(images) {
    const dir = Buffer.alloc(6 + images.length * 16);
    dir.writeUInt16LE(1, 2);
    dir.writeUInt16LE(images.length, 4);
    let offset = dir.length;
    images.forEach(({ size, data }, i) => {
        const pos = 6 + i * 16;
        dir[pos] = dir[pos + 1] = size;
        dir.writeUInt16LE(1, pos + 4);
        dir.writeUInt16LE(32, pos + 6);
        dir.writeUInt32LE(data.length, pos + 8);
        dir.writeUInt32LE(offset, pos + 12);
        offset += data.length;
    });
    return Buffer.concat([dir, ...images.map(img => img.data)]);
}

async function render(page, svg, width, height, pixels = false) {
    const result = await page.evaluate(async ({svg, width, height, pixels}) => {
        const img = new Image();
        const markup = svg.replace('<svg ', '<svg width="' + width + '" height="' + height + '" ');
        img.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(markup);
        await img.decode();
        const canvas = document.createElement('canvas');
        canvas.width = width;
        canvas.height = height;
        const ctx = canvas.getContext('2d');
        ctx.drawImage(img, 0, 0);
        const rgba = pixels ? Array.from(ctx.getImageData(0, 0, width, height).data) : [];
        return {png: canvas.toDataURL().split(',')[1], rgba};
    }, {svg, width, height, pixels});
    return { png: Buffer.from(result.png, 'base64'), rgba: result.rgba };
}

async function main() {
    const light = lockup(ink);
    const dark = lockup(snow);
    const mono = icon.replace(/fill="#[0-9a-f]{6}"/ig, 'fill="currentColor"');
    const files = new Map([
        ['logo.svg', lockup(ink, true)], ['logo-light.svg', light],
        ['logo-dark.svg', dark], ['icon-mono.svg', mono]
    ]);
    // 架构图只同步标识，示例 slot 位置和组件仍由原始 SVG 描述。
    const pictures = path.resolve(__dirname, '../../doc/pictures');
    const diagram = path.join(pictures, 'architecture.svg');
    const source = fs.readFileSync(diagram, 'utf8');
    const marker = /<!-- brand:start -->[\s\S]*?<!-- brand:end -->/;
    if (!marker.test(source)) throw Error('架构图缺少品牌标记');
    const drawing = source.replace(marker,
        '<!-- brand:start -->\n' + inner(light).split('\n').filter(Boolean).map(line => '    ' + line).join('\n') +
        '\n    <!-- brand:end -->');
    const browser = await chromium.launch();
    try {
        const page = await browser.newPage({colorScheme: 'light'});
        await page.route('**/*', route => route.abort());
        const architecture = await render(page, drawing, 2400, 1292);
        fs.writeFileSync(diagram, drawing);
        fs.writeFileSync(path.join(pictures, 'architecture.png'), architecture.png);
        const sizes = [];
        for (const size of [16, 32, 48, 64, 128, 256, 512, 1024]) {
            const { png, rgba } = await render(page, icon, size, size, size <= 48);
            files.set('icon-' + size + '.png', png);
            if (size <= 48) sizes.push({size, data: dib(size, rgba)});
        }
        files.set('favicon.ico', ico(sizes));
        for (const [name, source] of [['logo.png', light], ['logo-dark.png', dark]]) {
            files.set(name, (await render(page, source, 1680, 384)).png);
        }
        const preview = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1120 300">' +
            '<path fill="#f7fafc" d="M0 0H560V300H0Z"/><path fill="#101922" d="M560 0H1120V300H560Z"/>' +
            [light, dark].map((svg, i) => '<g transform="translate(' + (560 * i + 70) + ' 102) scale(1.5)">' +
                inner(svg) + '</g>').join('') + '</svg>';
        files.set('preview.png', (await render(page, preview, 1120, 300)).png);
    } finally {
        await browser.close();
    }
    for (const [name, data] of files) write(name, data);
    fs.mkdirSync(path.join(fe, 'brand'), {recursive:true});
    for (const name of ['icon.svg', 'wordmark.svg', 'logo-light.svg']) {
        fs.copyFileSync(path.join(brand, name), path.join(fe, 'brand', name));
    }
    fs.copyFileSync(path.join(brand, 'favicon.ico'), path.join(fe, 'favicon.ico'));
    fs.copyFileSync(path.join(brand, 'icon.svg'), path.resolve(__dirname, '../../site/static/favicon.svg'));
}

main().catch(err => { console.error(err); process.exitCode = 1; });

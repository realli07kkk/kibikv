#!/usr/bin/env node
'use strict';

// 仅设计维护者需要 Playwright。正常编译直接使用已提交的资源。
const fs = require('node:fs');
const path = require('node:path');
const { createRequire } = require('node:module');
const fromBrowser = createRequire(path.resolve(__dirname, '../validation/browser/package.json'));
const { chromium } = fromBrowser('@playwright/test');
const brand = path.resolve(__dirname, '../../assets/brand');
const consoleAssets = path.resolve(__dirname, '../../cmd/console/assets');
const read = name => fs.readFileSync(path.join(brand, name), 'utf8');
const write = (name, data) => fs.writeFileSync(path.join(brand, name), data);
const inner = svg => svg.slice(svg.indexOf('>') + 1, svg.lastIndexOf('</svg>')).trimEnd();
const ink = '#152B3B';
const snow = '#F0F6FC';
const glass = fs.readFileSync(path.join(brand, 'icon-glass.png'));
const type = read('wordmark.svg');

// SVG 既会作为 img 加载，也会内联在登录页和架构图里，不能依赖相对路径。
function iconSVG(png) {
    return '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">\n' +
        '  <image width="64" height="64" href="data:image/png;base64,' + png.toString('base64') + '"/>\n</svg>\n';
}

function lockup(icon, color, adaptive = false) {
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

async function render(page, source, width, height, pixels = false) {
    const src = Buffer.isBuffer(source)
        ? 'data:image/png;base64,' + source.toString('base64')
        : 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(
            source.replace('<svg ', '<svg width="' + width + '" height="' + height + '" '));
    const result = await page.evaluate(async ({src, width, height, pixels}) => {
        const img = new Image();
        img.src = src;
        await img.decode();
        const canvas = document.createElement('canvas');
        canvas.width = width;
        canvas.height = height;
        const ctx = canvas.getContext('2d');
        ctx.imageSmoothingQuality = 'high';
        ctx.drawImage(img, 0, 0, width, height);
        // PNG 有独立的固有尺寸。防止缩略图只截到母版左上角却仍能正常解码。
        if (src.startsWith('data:image/png;')) {
            if (img.naturalWidth !== img.naturalHeight) throw Error('图标母版应为正方形');
            const alpha = (x, y) => ctx.getImageData(Math.floor(width * x), Math.floor(height * y), 1, 1).data[3];
            const centers = [[.18, .25], [.18, .75], [.66, .25], [.66, .75], [.37, .49]];
            if (centers.some(([x, y]) => alpha(x, y) < 128) || alpha(.5, .05) > 32) {
                throw Error(width + 'px 图标分片、菱形或留白异常');
            }
        }
        const rgba = pixels ? Array.from(ctx.getImageData(0, 0, width, height).data) : [];
        return {png: canvas.toDataURL().split(',')[1], rgba};
    }, {src, width, height, pixels});
    return { png: Buffer.from(result.png, 'base64'), rgba: result.rgba };
}

async function main() {
    const files = new Map();
    // 架构图只同步标识，示例 slot 位置和组件仍由原始 SVG 描述。
    const pictures = path.resolve(__dirname, '../../doc/pictures');
    const diagram = path.join(pictures, 'architecture.svg');
    const source = fs.readFileSync(diagram, 'utf8');
    const marker = /<!-- brand:start -->[\s\S]*?<!-- brand:end -->/;
    if (!marker.test(source)) throw Error('架构图缺少品牌标记');
    const browser = await chromium.launch();
    try {
        const page = await browser.newPage({colorScheme: 'light'});
        await page.route('**/*', route => route.abort());
        const sizes = [];
        for (const size of [16, 32, 48, 64, 128, 256, 512, 1024]) {
            const { png, rgba } = await render(page, glass, size, size, size <= 48);
            files.set('icon-' + size + '.png', png);
            if (size <= 48) sizes.push({size, data: dib(size, rgba)});
        }
        files.set('favicon.ico', ico(sizes));
        const icon = iconSVG(files.get('icon-512.png'));
        const mark = iconSVG(files.get('icon-256.png'));
        const light = lockup(mark, ink);
        const dark = lockup(mark, snow);
        files.set('icon.svg', icon);
        files.set('logo.svg', lockup(mark, ink, true));
        files.set('logo-light.svg', light);
        files.set('logo-dark.svg', dark);
        for (const [name, color] of [['logo.png', ink], ['logo-dark.png', snow]]) {
            files.set(name, (await render(page, lockup(icon, color), 1680, 384)).png);
        }
        const preview = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1120 300">' +
            '<path fill="#f7fafc" d="M0 0H560V300H0Z"/><path fill="#101922" d="M560 0H1120V300H560Z"/>' +
            [light, dark].map((svg, i) => '<g transform="translate(' + (560 * i + 70) + ' 102) scale(1.5)">' +
                inner(svg) + '</g>').join('') + '</svg>';
        files.set('preview.png', (await render(page, preview, 1120, 300)).png);
        // 控制台、登录页、文档站和架构图只显示小图标，避免内嵌整张母版。
        const small = iconSVG(files.get('icon-128.png'));
        const smallLogo = lockup(small, ink);
        const drawing = source.replace(marker,
            '<!-- brand:start -->\n' + inner(smallLogo).split('\n').filter(Boolean).map(line => '    ' + line).join('\n') +
            '\n    <!-- brand:end -->');
        const architecture = await render(page, drawing, 2400, 1292);
        fs.writeFileSync(diagram, drawing);
        fs.writeFileSync(path.join(pictures, 'architecture.png'), architecture.png);
        fs.mkdirSync(path.join(consoleAssets, 'brand'), {recursive:true});
        fs.writeFileSync(path.join(consoleAssets, 'brand/icon.svg'), small);
        fs.writeFileSync(path.join(consoleAssets, 'brand/logo-light.svg'), smallLogo);
        fs.writeFileSync(path.resolve(__dirname, '../../site/static/favicon.svg'), small);
    } finally {
        await browser.close();
    }
    for (const [name, data] of files) write(name, data);
    fs.copyFileSync(path.join(brand, 'wordmark.svg'), path.join(consoleAssets, 'brand/wordmark.svg'));
    fs.copyFileSync(path.join(brand, 'favicon.ico'), path.join(consoleAssets, 'favicon.ico'));
}

main().catch(err => { console.error(err); process.exitCode = 1; });

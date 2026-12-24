# KibiKV 品牌资源

![KibiKV 浅色与深色效果](preview.png)

四块青蓝色玻璃分片围绕冰青色菱形汇合，留白勾出 K。Kibi 代表 2¹⁰，呼应 1024 个 slot 在客户端呈现为一个逻辑数据库。字标为独立绘制的轮廓，不需要系统字体。

## 选择文件

| 场景 | 文件 |
| --- | --- |
| 彩色图标 | [icon.svg](icon.svg) · [透明 PNG 母版](icon-glass.png) |
| 单色印刷 | [icon-mono.svg](icon-mono.svg) |
| 随系统切换的横版 | [logo.svg](logo.svg) |
| 浅色背景 | [logo-light.svg](logo-light.svg) · [logo.png](logo.png) |
| 深色背景 | [logo-dark.svg](logo-dark.svg) · [logo-dark.png](logo-dark.png) |
| 浏览器与应用图标 | [favicon.ico](favicon.ico) · [16 px](icon-16.png) · [32 px](icon-32.png) · [48 px](icon-48.png) · [64 px](icon-64.png) · [128 px](icon-128.png) · [256 px](icon-256.png) · [512 px](icon-512.png) · [1024 px](icon-1024.png) |

横版图请等比缩放，周围至少留出中心菱形一边的空间。小于 96 px 的横向区域使用独立图标。彩色 SVG 内嵌透明 PNG 以保留玻璃折射细节，独立图标内嵌 512 px，横版内嵌 256 px。大图优先使用母版。单色版是使用 `currentColor` 的矢量轮廓，内联时继承前景色。ICO 包含 16、32、48 像素的 32 位 DIB 和透明掩码。

## 重新生成

彩色图标从 [icon-glass.png](icon-glass.png) 导出，各尺寸共用同一张方形透明母版。字标源为 [wordmark.svg](wordmark.svg)。轮廓变化时同步调整 [icon-mono.svg](icon-mono.svg)。下列操作只在更新品牌时需要，正常 Go 构建直接读取已提交的文件。

```sh
# 首次准备，复用控制台测试锁定的 Playwright 及 Chromium
(cd scripts/validation/browser && npm ci && ./node_modules/.bin/playwright install chromium)
node scripts/brand/render.cjs
```

[生成脚本](../../scripts/brand/render.cjs)在本地组合字标、导出各尺寸图像并检查四块分片、中心菱形和透明留白。控制台、用户站的 [favicon.svg](../../site/static/favicon.svg) 和架构图使用内嵌 128 px 图标的精简版。脚本同时同步 `cmd/console/assets/favicon.ico`。如更改文件名，同时更新根 Makefile 的 `CONSOLE_RUNTIME_ASSETS`。

替换 favicon 时同步更新 [控制台入口](../../cmd/console/assets/index.html) 和 [登录页](../../cmd/console/console_login.go) 的图标版本参数。运行 `make kibikv-console` 重建内嵌登录标志并刷新静态资源。提交前检查 `git diff`，在明暗背景上分别查看预览与最小图标。

[系统架构图](../../doc/pictures/architecture.svg)中的架构说明可以直接编辑。脚本会同步两个 `brand` 标记之间的标志并导出 [PNG](../../doc/pictures/architecture.png)。控制台截图的生成步骤见[前端说明](../../cmd/console/assets/README.md#控制台截图)。

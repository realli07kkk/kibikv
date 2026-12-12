'use strict';

// 同一份本地验证脚本兼容两种环境变量。显式的非空新值优先。
module.exports = name => process.env['KIBIKV_' + name] || process.env['CODIS_' + name];

'use strict';

// 当前变量优先，兼容此前的 KibiKV 和 Codis 验证环境。
module.exports = name => {
  const previous = name.replace(/^CONSOLE_/, 'FE_').replace(/^CORE_/, 'DASHBOARD_');
  return process.env['KIBIKV_' + name] || process.env['KIBIKV_' + previous] || process.env['CODIS_' + previous];
};

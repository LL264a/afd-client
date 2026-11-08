const fs = require('fs');
let s = fs.readFileSync('engine/config.go', 'utf8');
const a = '\t// SpeedSchedule v0.18.0: 计划限速规则文本 (每行 "HH:MM-HH:MM MB/s",';
const b = [
  '\t// AutoRetryMax v0.23.0: 任务级失败自动重试次数上限 (0 = 关; 默认 3)。',
  '\tAutoRetryMax int `json:"auto_retry_max,omitempty"`',
  '\t// Queues v0.23.0: 下载队列 (main 内置, MaxConcurrent=0 不限)。',
  '\tQueues []QueueConf `json:"queues,omitempty"`',
  '\t// SiteAuths v0.23.0: 站点认证库 (按 host 记请求头, 新任务自动带)。',
  '\tSiteAuths []SiteAuth `json:"site_auths,omitempty"`',
  '\t// AutoCategory v0.23.0: 按扩展名自动归档到下载根子目录 (默认目录时生效)。',
  '\tAutoCategory bool `json:"auto_category,omitempty"`',
  '\t// ProxyURL v0.23.0: 下载/面板代理 (空=系统环境变量; direct=直连;',
  '\t// http(s)://host:port 或 socks5://host:port)。保存后重启生效。',
  '\tProxyURL string `json:"proxy_url,omitempty"`',
  a,
].join('\n');
if (!s.includes(a)) { console.log('MISS'); process.exit(1); }
s = s.replace(a, b);
fs.writeFileSync('engine/config.go', s);
console.log('OK');

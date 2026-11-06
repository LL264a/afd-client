# e2e_install_test.ps1 - 静默安装 + 全量验证 (文件/快捷方式/启动/单实例)
$ErrorActionPreference = 'Stop'
$setup = 'E:\Work\DeepSeek\afd-client\build\installer\output\AFD-Client-Setup-v0.10.0.exe'
$appDir = Join-Path $env:LOCALAPPDATA 'Programs\afd-client'

# ---- 1. 静默安装 ----
$p = Start-Process -FilePath $setup -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -PassThru
$p.WaitForExit()
"setup exit code: $($p.ExitCode) (期望 0)"

# ---- 2. 文件验证 ----
$checks = @(
  @{ path = (Join-Path $appDir 'afd-client.exe'); desc = '主程序' },
  @{ path = (Join-Path $appDir 'unins000.exe');   desc = '卸载器' },
  @{ path = (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\AFD 客户端.lnk'); desc = '开始菜单快捷方式' },
  @{ path = (Join-Path ([Environment]::GetFolderPath('Desktop')) 'AFD 客户端.lnk'); desc = '桌面快捷方式' }
)
$fail = 0
foreach ($c in $checks) {
  $ok = Test-Path -LiteralPath $c.path
  "{0}: {1} -> {2}" -f $(if ($ok) {'PASS'} else {'FAIL'}), $c.desc, $c.path
  if (-not $ok) { $fail++ }
}
# 自启动应未勾选 → 不存在
$startupLnk = Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\Startup\AFD 客户端.lnk'
if (Test-Path -LiteralPath $startupLnk) { "FAIL: 自启动未勾选却创建了快捷方式"; $fail++ } else { "PASS: 自启动未创建 (默认未勾选)" }

# ---- 3. 启动已安装版 + 单实例 ----
$run = Start-Process -FilePath (Join-Path $appDir 'afd-client.exe') -PassThru
Start-Sleep -Seconds 7
$run.Refresh()
$alive = -not $run.HasExited
"hwnd=$($run.MainWindowHandle) installed app alive=$alive"
if (-not $alive) { 'FAIL: installed app not running'; exit 1 }

# 第二实例 (开发目录构建) 应自动退出
$second = Start-Process -FilePath 'E:\Work\DeepSeek\afd-client\build\bin\afd-client.exe' -PassThru
Start-Sleep -Seconds 3
"second instance exited=$($second.HasExited) (期望 True)"
if (-not $second.HasExited) { Stop-Process -Id $second.Id -Force }
Stop-Process -Id $run.Id -Force
Start-Sleep -Seconds 1

if ($fail -gt 0) { "RESULT: $fail check(s) failed"; exit 1 }
'RESULT: ALL PASS'

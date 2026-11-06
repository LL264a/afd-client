# e2e_close_branches.ps1 - E2E 分支: close_action=tray 隐藏窗口; close_action=exit 放行退出
$ErrorActionPreference = 'Continue'
$exe = 'E:\Work\DeepSeek\afd-client\build\bin\afd-client.exe'

Add-Type -Namespace W2 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, uint m, IntPtr w, IntPtr l);
"@

$tmpCfg = Join-Path $env:TEMP ('afd-e2e-' + [guid]::NewGuid().ToString('N') + '.json')

# ---- 分支 A: tray → WM_CLOSE 后窗口隐藏、进程存活 ----
[IO.File]::WriteAllText($tmpCfg, '{ "close_action": "tray" }', [Text.UTF8Encoding]::new($false))
$env:AFD_CLIENT_CONFIG = $tmpCfg
$p = Start-Process -FilePath $exe -PassThru
Start-Sleep -Seconds 7
$p.Refresh()
$hwnd = $p.MainWindowHandle
"tray: hwnd=$hwnd"
if ($hwnd -eq [IntPtr]::Zero) { Stop-Process -Id $p.Id -Force; Remove-Item $tmpCfg -EA SilentlyContinue; 'FAIL: no window'; exit 1 }
[W2.U32]::PostMessage($hwnd, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero) | Out-Null
Start-Sleep -Seconds 3
$p.Refresh()
$hidden = $p.MainWindowHandle -eq [IntPtr]::Zero
$alive = -not $p.HasExited
"tray: after WM_CLOSE hidden=$hidden alive=$alive (expect True/True)"
if (-not ($hidden -and $alive)) { Stop-Process -Id $p.Id -Force -EA SilentlyContinue; Remove-Item $tmpCfg -EA SilentlyContinue; 'FAIL: tray branch'; exit 1 }
Stop-Process -Id $p.Id -Force
Start-Sleep -Seconds 1

# ---- 分支 B: exit → WM_CLOSE 后进程退出 (托盘一并收尾) ----
[IO.File]::WriteAllText($tmpCfg, '{ "close_action": "exit" }', [Text.UTF8Encoding]::new($false))
$p2 = Start-Process -FilePath $exe -PassThru
Start-Sleep -Seconds 7
$p2.Refresh()
$hwnd2 = $p2.MainWindowHandle
"exit: hwnd=$hwnd2"
if ($hwnd2 -eq [IntPtr]::Zero) { Stop-Process -Id $p2.Id -Force -EA SilentlyContinue; Remove-Item $tmpCfg -EA SilentlyContinue; 'FAIL: no window'; exit 1 }
[W2.U32]::PostMessage($hwnd2, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero) | Out-Null
$gone = $p2.WaitForExit(6000)
"exit: after WM_CLOSE exited=$($p2.HasExited) (期望 True)"
if (-not $gone) { Stop-Process -Id $p2.Id -Force -EA SilentlyContinue; Remove-Item $tmpCfg -EA SilentlyContinue; 'FAIL: exit branch'; exit 1 }

Remove-Item $tmpCfg -EA SilentlyContinue
Remove-Item Env:AFD_CLIENT_CONFIG
'PASS: tray-hide branch + exit branch'

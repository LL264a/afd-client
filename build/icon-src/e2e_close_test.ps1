# e2e_close_test.ps1 - E2E: WM_CLOSE (点 X) 后进程必须存活 (询问框拦截), 托盘常驻
$ErrorActionPreference = 'Continue'
$exe = 'E:\Work\DeepSeek\afd-client\build\bin\afd-client.exe'

Add-Type -Namespace W -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, uint m, IntPtr w, IntPtr l);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr FindWindow(string c, string t);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool EnumWindows(IntPtr cb, IntPtr l);
"@

$p = Start-Process -FilePath $exe -PassThru
Start-Sleep -Seconds 7
"started pid=$($p.Id) alive=$(-not $p.HasExited)"

$p.Refresh()
$hwnd = $p.MainWindowHandle
"main hwnd=$hwnd"
if ($hwnd -eq [IntPtr]::Zero) { Stop-Process -Id $p.Id -Force; 'FAIL: window not found'; exit 1 }

# WM_CLOSE (0x0010) = 点右上角 X。close_action 默认 ask → 前端弹询问框, 进程必须活着
[W.U32]::PostMessage($hwnd, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero) | Out-Null
Start-Sleep -Seconds 3
"after WM_CLOSE exited=$($p.HasExited)  (期望 False - 询问框拦截)"
if ($p.HasExited) { 'FAIL: process exited on first close'; exit 1 }

# 再关一次 (询问框还挂着, 同样应拦截)
[W.U32]::PostMessage($hwnd, 0x0010, [IntPtr]::Zero, [IntPtr]::Zero) | Out-Null
Start-Sleep -Seconds 2
"after 2nd WM_CLOSE exited=$($p.HasExited)  (期望 False)"
if ($p.HasExited) { 'FAIL: process exited on second close'; exit 1 }

'PASS: close stays alive (tray-resident close flow)'
Stop-Process -Id $p.Id -Force
'killed test instance'

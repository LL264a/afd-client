# v12_e2e.ps1 - v0.12.0 重装 + 截图验证 (默认视图 / 坐标点历史)
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace W7 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$setup = 'E:\Work\DeepSeek\afd-client\build\installer\output\AFD-Client-Setup-v0.12.0.exe'

function Kill-App { Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force; Start-Sleep -Seconds 1 }

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $proc) { throw "app not running: $name" }
    Start-Sleep -Seconds 2
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    if ($hwnd -eq [IntPtr]::Zero) { throw "no window: $name" }
    $r = New-Object W7.U32+RECT
    [W7.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W7.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "E:\Work\DeepSeek\afd-client\build\installer\v12-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
    return $hwnd
}

function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy) {
    # 客户区坐标点击 (窗口 1120x720, DPI=1; 内容顶起于原生标题栏 ~32px)
    $r = New-Object W7.U32+RECT
    [W7.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [W7.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 250
    [W7.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    [W7.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
}

# ---- 0. 重装 ----
Kill-App
$p = Start-Process -FilePath $setup -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -PassThru
$p.WaitForExit()
"reinstall exit code: $($p.ExitCode)"

# ---- 1. 默认视图 (筛选行可见) ----
$installed = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'
$proc = Start-Process -FilePath $installed -PassThru
Start-Sleep -Seconds 9
$proc.Refresh()
$hwnd = Shot 'default'
# ---- 2. 坐标点「历史」(侧栏第 3 项, 客户区 ~ (85, 185)) ----
Click-Client $hwnd 85 185
Start-Sleep -Seconds 2
$hwnd2 = Shot 'history'
Click-Client $hwnd2 85 100
Start-Sleep -Seconds 1
Kill-App
'V12 E2E DONE'

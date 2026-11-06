# click_test.ps1 - 坐标点击有效性验证 (设置页可辨, 再点历史)
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace W8 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $proc) { throw "app not running" }
    Start-Sleep -Seconds 2
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    $r = New-Object W8.U32+RECT
    [W8.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W8.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "E:\Work\DeepSeek\afd-client\build\installer\click-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
    return $hwnd
}

function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy) {
    [W8.U32]::SetForegroundWindow($hwnd) | Out-Null
    Start-Sleep -Milliseconds 400
    $r = New-Object W8.U32+RECT
    [W8.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [W8.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 350
    [W8.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 80
    [W8.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 300
}

Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1
$installed = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'
Start-Process -FilePath $installed | Out-Null
Start-Sleep -Seconds 9
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
"hwnd=$hwnd"

# 点击「设置」(客户区 ~ (85, 213)) —— 视图切到设置 = 点击链路有效
Click-Client $hwnd 85 213
$h1 = Shot 'set'
# 点击「历史」(客户区 ~ (85, 185))
Click-Client $h1 85 185
$h2 = Shot 'hist'

Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
'CLICK TEST DONE'

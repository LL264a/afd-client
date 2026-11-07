# v160_e2e5.ps1 - 等探测 → 开始下载 → 轮询任务完成 → 截详情
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace W6 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
[W6.U32]::SetForegroundWindow($hwnd) | Out-Null
Start-Sleep -Milliseconds 600
$r = New-Object W6.U32+RECT
[W6.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
function Shot([string]$name) {
    $r2 = New-Object W6.U32+RECT
    [W6.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
    $ww = $r2.Right - $r2.Left; $hh = $r2.Bottom - $r2.Top
    $bmp = New-Object System.Drawing.Bitmap($ww, $hh)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W6.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $name.png"
}
function Click-Client([int]$cx, [int]$cy) {
    [W6.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 400
    [W6.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 110
    [W6.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 1500
    Write-Host "clicked ($cx,$cy)"
}
Start-Sleep -Seconds 3       # 探测完成
Click-Client 773 517         # 开始下载
Start-Sleep -Seconds 6       # 1MB 直链应完成
Shot 'v160-e2e5-task'
'DONE'

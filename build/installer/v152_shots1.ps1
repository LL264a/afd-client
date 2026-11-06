# v152_shots1.ps1 - 基线截图: 下载页 + 设置页 (亮色主题 + 壁纸)
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace V5 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr a, int x, int y, int cx, int cy, uint f);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
[V5.U32]::SetWindowPos($hwnd, [IntPtr](-1), 0, 0, 0, 0, 0x0003) | Out-Null
Start-Sleep -Milliseconds 600
$r = New-Object V5.U32+RECT
[V5.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
Write-Host "window: $($r.Left),$($r.Top) $($r.Right-$r.Left)x$($r.Bottom-$r.Top)"
function Shot([string]$name) {
    $r2 = New-Object V5.U32+RECT
    [V5.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
    $w = $r2.Right - $r2.Left; $h = $r2.Bottom - $r2.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [V5.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $name.png"
}
function Click-Client([int]$cx, [int]$cy) {
    [V5.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 300
    [V5.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 90
    [V5.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 1200
}
Shot 'v152-dl'
Click-Client 44 307
Shot 'v152-set'
[V5.U32]::SetWindowPos($hwnd, [IntPtr](-2), 0, 0, 0, 0, 0x0003) | Out-Null
'DONE'

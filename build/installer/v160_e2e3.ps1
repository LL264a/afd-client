# v160_e2e3.ps1 - MoveWindow 强制尺寸 + rect 刷新校验
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace W4 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool MoveWindow(IntPtr h, int x, int y, int w, int hh, bool repaint);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool IsIconic(IntPtr h);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr h, int cmd);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
if ([W4.U32]::IsIconic($hwnd)) { [W4.U32]::ShowWindow($hwnd, 9) | Out-Null }  # SW_RESTORE
[W4.U32]::MoveWindow($hwnd, 400, 156, 1120, 720, $true) | Out-Null
[W4.U32]::SetForegroundWindow($hwnd) | Out-Null
Start-Sleep -Milliseconds 1200
$r = New-Object W4.U32+RECT
[W4.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
$w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
Write-Host "rect: $($r.Left),$($r.Top) ${w}x${h}"
if ($w -lt 500) { throw "window too small: ${w}x${h}" }
function Shot([string]$name) {
    $r2 = New-Object W4.U32+RECT
    [W4.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
    $ww = $r2.Right - $r2.Left; $hh = $r2.Bottom - $r2.Top
    $bmp = New-Object System.Drawing.Bitmap($ww, $hh)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W4.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $name.png (${ww}x${hh})"
}
function Click-Client([int]$cx, [int]$cy) {
    [W4.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 600
    [W4.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 130
    [W4.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 2200
    Write-Host "clicked ($cx,$cy)"
}
Click-Client 1026 122
Shot 'v160-e2e3-open'
[System.Windows.Forms.SendKeys]::SendWait("http://speedtest.tele2.net/1MB.zip")
Start-Sleep -Milliseconds 1200
Shot 'v160-e2e3-filled'
Click-Client 790 497
Shot 'v160-e2e3-confirm'
'DONE'

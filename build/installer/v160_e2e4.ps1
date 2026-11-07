# v160_e2e4.ps1 - 对话框已开: 点 textarea → 输入 → 下载
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace W5 -Name U32 -MemberDefinition @"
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
[W5.U32]::SetForegroundWindow($hwnd) | Out-Null
Start-Sleep -Milliseconds 900
$r = New-Object W5.U32+RECT
[W5.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
Write-Host "rect: $($r.Left),$($r.Top) $($r.Right-$r.Left)x$($r.Bottom-$r.Top)"
function Shot([string]$name) {
    $r2 = New-Object W5.U32+RECT
    [W5.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
    $ww = $r2.Right - $r2.Left; $hh = $r2.Bottom - $r2.Top
    $bmp = New-Object System.Drawing.Bitmap($ww, $hh)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W5.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $name.png"
}
function Click-Client([int]$cx, [int]$cy) {
    [W5.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 500
    [W5.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 130
    [W5.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 1200
    Write-Host "clicked ($cx,$cy)"
}
Click-Client 560 340
[System.Windows.Forms.SendKeys]::SendWait("http://speedtest.tele2.net/1MB.zip")
Start-Sleep -Milliseconds 1000
Shot 'v160-e2e4-filled'
Click-Client 790 497
Shot 'v160-e2e4-confirm'
'DONE'

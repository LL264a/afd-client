# cluster_click_test.ps1 - 点集群图标应在位 (客户区 ~(44,263)), 落集群页并截图
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace WY -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
$r = New-Object WY.U32+RECT
[WY.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
[WY.U32]::SetCursorPos($r.Left + 44, $r.Top + 263) | Out-Null
Start-Sleep -Milliseconds 350
[WY.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 90
[WY.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Seconds 3
$r2 = New-Object WY.U32+RECT
[WY.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
$w = $r2.Right - $r2.Left; $h = $r2.Bottom - $r2.Top
$bmp = New-Object System.Drawing.Bitmap($w, $h)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$hdc = $g.GetHdc()
[WY.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
$g.ReleaseHdc($hdc); $g.Dispose()
$bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\cluster-click-check.png", [System.Drawing.Imaging.ImageFormat]::Png)
$bmp.Dispose()
Write-Host "shot cluster-click-check.png"

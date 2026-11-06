# lib_click2.ps1 - 置顶+点文件库(第2图标 y=205)+截图
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace V4 -Name U32 -MemberDefinition @"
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
[V4.U32]::SetWindowPos($hwnd, [IntPtr](-1), 0, 0, 0, 0, 0x0003) | Out-Null
Start-Sleep -Milliseconds 500
$r = New-Object V4.U32+RECT
[V4.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
[V4.U32]::SetCursorPos($r.Left + 44, $r.Top + 155) | Out-Null
Start-Sleep -Milliseconds 350
[V4.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 90
[V4.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Seconds 3
$r2 = New-Object V4.U32+RECT
[V4.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
$w = $r2.Right - $r2.Left; $h = $r2.Bottom - $r2.Top
$bmp = New-Object System.Drawing.Bitmap($w, $h)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$hdc = $g.GetHdc()
[V4.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
$g.ReleaseHdc($hdc); $g.Dispose()
$bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\final-lib3.png", [System.Drawing.Imaging.ImageFormat]::Png)
$bmp.Dispose()
[V4.U32]::SetWindowPos($hwnd, [IntPtr](-2), 0, 0, 0, 0, 0x0003) | Out-Null
Write-Host "shot final-lib3.png"

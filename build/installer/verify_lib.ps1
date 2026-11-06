# verify_lib.ps1 - 落点校验 + 点文件库 + 截图
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace VZ2 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr a, int x, int y, int cx, int cy, uint f);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr WindowFromPoint(POINT p);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr GetAncestor(IntPtr h, uint f);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
public struct POINT { public int X; public int Y; }
"@
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
[VZ2.U32]::SetWindowPos($hwnd, [IntPtr](-1), 0, 0, 0, 0, 0x0003) | Out-Null
Start-Sleep -Milliseconds 500
$r = New-Object VZ2.U32+RECT
[VZ2.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
$tx = $r.Left + 44
$ty = $r.Top + 186
$pt = New-Object VZ2.U32+POINT
$pt.X = $tx; $pt.Y = $ty
$hit = [VZ2.U32]::WindowFromPoint($pt)
$root = [VZ2.U32]::GetAncestor($hit, 2)
Write-Host "point($tx,$ty) hit=$hit root=$root expect=$hwnd match=$($root -eq $hwnd)"
[VZ2.U32]::SetCursorPos($tx, $ty) | Out-Null
Start-Sleep -Milliseconds 300
[VZ2.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 90
[VZ2.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Seconds 3
$r2 = New-Object VZ2.U32+RECT
[VZ2.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
$w = $r2.Right - $r2.Left; $h = $r2.Bottom - $r2.Top
$bmp = New-Object System.Drawing.Bitmap($w, $h)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$hdc = $g.GetHdc()
[VZ2.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
$g.ReleaseHdc($hdc); $g.Dispose()
$bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\verify-lib.png", [System.Drawing.Imaging.ImageFormat]::Png)
$bmp.Dispose()
[VZ2.U32]::SetWindowPos($hwnd, [IntPtr](-2), 0, 0, 0, 0, 0x0003) | Out-Null
Write-Host "shot verify-lib.png"

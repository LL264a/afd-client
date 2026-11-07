# v160_batch.ps1 - 批量导入直链 (无确认框, 直接建任务)
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace W9 -Name U32 -MemberDefinition @"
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
[W9.U32]::SetForegroundWindow($hwnd) | Out-Null
Start-Sleep -Milliseconds 900
$r = New-Object W9.U32+RECT
[W9.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
function Shot([string]$name) {
    $r2 = New-Object W9.U32+RECT
    [W9.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
    $ww = $r2.Right - $r2.Left; $hh = $r2.Bottom - $r2.Top
    $bmp = New-Object System.Drawing.Bitmap($ww, $hh)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W9.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $name.png"
}
function Click-Client([int]$cx, [int]$cy) {
    [W9.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 500
    [W9.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 120
    [W9.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 2000
    Write-Host "clicked ($cx,$cy)"
}
Click-Client 945 122        # 批量导入
Shot 'v160-batch-dlg'
[W9.U32]::SetCursorPos($r.Left + 560, $r.Top + 330) | Out-Null
Start-Sleep -Milliseconds 400
[W9.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 100
[W9.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 800
[System.Windows.Forms.SendKeys]::SendWait("https://www.baidu.com/img/PCtm_d9c8750bed0b3c7d089fa7d55720d6cf.png")
Start-Sleep -Milliseconds 800
Shot 'v160-batch-filled'
'DONE'

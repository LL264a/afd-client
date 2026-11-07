# v160_e2e6.ps1 - 取消 → 新建 → 百度 logo (国内可达) → 下载
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace W8 -Name U32 -MemberDefinition @"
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
[W8.U32]::SetForegroundWindow($hwnd) | Out-Null
Start-Sleep -Milliseconds 700
$r = New-Object W8.U32+RECT
[W8.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
function Shot([string]$name) {
    $r2 = New-Object W8.U32+RECT
    [W8.U32]::GetWindowRect($hwnd, [ref]$r2) | Out-Null
    $ww = $r2.Right - $r2.Left; $hh = $r2.Bottom - $r2.Top
    $bmp = New-Object System.Drawing.Bitmap($ww, $hh)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W8.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $name.png"
}
function Click-Client([int]$cx, [int]$cy) {
    [W8.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 500
    [W8.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 120
    [W8.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 1800
    Write-Host "clicked ($cx,$cy)"
}
Click-Client 703 517        # 取消确认框
Click-Client 1026 122       # 新建任务
Click-Client 560 340        # textarea
[System.Windows.Forms.SendKeys]::SendWait("https://www.baidu.com/img/PCtm_d9c8750bed0b3c7d089fa7d55720d6cf.png")
Start-Sleep -Milliseconds 900
Click-Client 790 497        # 下载
Start-Sleep -Seconds 4      # 探测
Shot 'v160-e2e6-confirm'
Click-Client 773 517        # 开始下载
Start-Sleep -Seconds 5
Shot 'v160-e2e6-task'
'DONE'

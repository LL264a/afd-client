# v13u_step6.ps1 - 建慢速任务 → 下载中详情截图 → 完成态截图
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace WU -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr after, int x, int y, int cx, int cy, uint f);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$dir = 'E:\Work\DeepSeek\afd-client\build\installer'

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    Start-Sleep -Seconds 1
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    $r = New-Object WU.U32+RECT
    [WU.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [WU.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "$dir\v13u-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
}
function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy) {
    $r = New-Object WU.U32+RECT
    [WU.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [WU.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 300
    [WU.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 90
    [WU.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 500
}

$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
[WU.U32]::SetWindowPos($hwnd, [IntPtr](-1), 0, 0, 0, 0, 0x0003) | Out-Null
Start-Sleep -Milliseconds 400

# 回下载页 + 清掉旧失败任务 (点两下 ✕: 位置来自之前截图)
Click-Client $hwnd 44 110      # 下载
Click-Client $hwnd 1029 214    # ✕ x.bin (失败)
Start-Sleep -Milliseconds 600
Click-Client $hwnd 1029 214    # ✕ 第二行 (若有)
Start-Sleep -Milliseconds 600

# 新建任务: 新建 → 填 URL → 下载 → 确认开始
Click-Client $hwnd 1038 114    # 新建任务
Start-Sleep -Seconds 1
Click-Client $hwnd 560 345     # 文本域
Set-Clipboard -Value 'http://127.0.0.1:47912/y.bin'
[System.Windows.Forms.SendKeys]::SendWait('^v')
Start-Sleep -Milliseconds 500
Click-Client $hwnd 785 495     # 下载
Start-Sleep -Seconds 2
Click-Client $hwnd 775 519     # 确认框: 开始下载
Start-Sleep -Seconds 3

# 下载中 → 点任务卡进详情 → 截图 (速度在进度条上)
Click-Client $hwnd 560 214     # 第一张卡 = y.bin (新任务在最上? 旧任务已清 → 是)
Start-Sleep -Seconds 1
Shot 'detail-down'

# 等完成 → 完成态截图
Start-Sleep -Seconds 30
Shot 'detail-done'

[WU.U32]::SetWindowPos($hwnd, [IntPtr](-2), 0, 0, 0, 0, 0x0003) | Out-Null
'STEP6 DONE'

# v13u_step2.ps1 - 置顶窗口 + 打开新建任务对话框 (强制点击落点)
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace WR -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr WindowFromPoint(POINT p);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr after, int x, int y, int cx, int cy, uint f);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
public struct POINT { public int X; public int Y; }
"@
$dir = 'E:\Work\DeepSeek\afd-client\build\installer'
$HWND_TOPMOST = [IntPtr](-1)
$HWND_NOTOPMOST = [IntPtr](-2)
$SWP_NOMOVE_NOSIZE = 0x0003

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $proc) { throw "app not running" }
    Start-Sleep -Seconds 2
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    $r = New-Object WR.U32+RECT
    [WR.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [WR.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "$dir\v13u-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
}

function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy, [int]$clicks = 1) {
    $r = New-Object WR.U32+RECT
    [WR.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [WR.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 250
    for ($i = 0; $i -lt $clicks; $i++) {
        [WR.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
        Start-Sleep -Milliseconds 90
        [WR.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
        Start-Sleep -Milliseconds 450
    }
}

$proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $proc) { throw "app not running" }
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
"hwnd=$hwnd"

# 置顶: 保证合成点击落在我们窗口上
[WR.U32]::SetWindowPos($hwnd, $HWND_TOPMOST, 0, 0, 0, 0, $SWP_NOMOVE_NOSIZE) | Out-Null
Start-Sleep -Milliseconds 500
# 验证落点
$pt = New-Object WR.U32+POINT
$pt.X = 400 + 1038; $pt.Y = 156 + 114
$hit = [WR.U32]::WindowFromPoint($pt)
"window-from-point=$hit (expect $hwnd)"

# 点「新建任务」(双击兜底激活)
Click-Client $hwnd 1038 114 2
Start-Sleep -Seconds 1
Shot 'dlg-open'

# 恢复非置顶 (礼貌)
[WR.U32]::SetWindowPos($hwnd, $HWND_NOTOPMOST, 0, 0, 0, 0, $SWP_NOMOVE_NOSIZE) | Out-Null
'STEP2 DONE'

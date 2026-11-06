# v13u_step4.ps1 - 填 URL → 确认 → 开始 → 失败任务卡截图
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type -Namespace WR -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr after, int x, int y, int cx, int cy, uint f);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$dir = 'E:\Work\DeepSeek\afd-client\build\installer'
$HWND_TOPMOST = [IntPtr](-1)
$HWND_NOTOPMOST = [IntPtr](-2)

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    Start-Sleep -Seconds 1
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
function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy) {
    $r = New-Object WR.U32+RECT
    [WR.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [WR.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 300
    [WR.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 90
    [WR.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 500
}

$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
[WR.U32]::SetWindowPos($hwnd, $HWND_TOPMOST, 0, 0, 0, 0, 0x0003) | Out-Null
Start-Sleep -Milliseconds 400

# 1) 剪贴板填 URL → 点文本域 → Ctrl+V
Set-Clipboard -Value 'http://127.0.0.1:47911/x.bin'
Click-Client $hwnd 560 345
[System.Windows.Forms.SendKeys]::SendWait('^v')
Start-Sleep -Milliseconds 600
Shot 'dlg-filled'

# 2) 点「下载」→ 确认对话框 (探测: 206 通过)
Click-Client $hwnd 785 495
Start-Sleep -Seconds 2
Shot 'confirm-dlg'

# 3) 点「开始下载」(确认框右下, 与 new-dlg 同位)
Click-Client $hwnd 785 495
Start-Sleep -Seconds 5
Shot 'failed-card'

[WR.U32]::SetWindowPos($hwnd, $HWND_NOTOPMOST, 0, 0, 0, 0, 0x0003) | Out-Null
'STEP4 DONE'

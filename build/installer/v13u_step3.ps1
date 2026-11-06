# v13u_step3.ps1 - 点击有效性阶梯测试: 文件库导航 → 新建任务按钮
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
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
$SWP_FLAGS = 0x0003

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

$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
[WR.U32]::SetWindowPos($hwnd, $HWND_TOPMOST, 0, 0, 0, 0, $SWP_FLAGS) | Out-Null
Start-Sleep -Milliseconds 400

# ① 点侧栏「文件库」(窄侧栏第 2 个图标, 客户区 ~(44, 158))
$r = New-Object WR.U32+RECT
[WR.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
[WR.U32]::SetCursorPos($r.Left + 44, $r.Top + 158) | Out-Null
Start-Sleep -Milliseconds 300
[WR.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 90
[WR.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 800
Shot 'click-lib'

# ② 点侧栏「下载」(客户区 ~(44, 110)) 回下载页
[WR.U32]::SetCursorPos($r.Left + 44, $r.Top + 110) | Out-Null
Start-Sleep -Milliseconds 300
[WR.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 90
[WR.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 800
Shot 'click-dl'

# ③ 点「新建任务」(客户区 ~(1038, 114))
[WR.U32]::SetCursorPos($r.Left + 1038, $r.Top + 114) | Out-Null
Start-Sleep -Milliseconds 300
[WR.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 90
[WR.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
Start-Sleep -Milliseconds 900
Shot 'click-newdlg'

[WR.U32]::SetWindowPos($hwnd, $HWND_NOTOPMOST, 0, 0, 0, 0, $SWP_FLAGS) | Out-Null
'STEP3 DONE'

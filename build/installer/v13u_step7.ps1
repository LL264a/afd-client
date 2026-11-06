# v13u_step7.ps1 - 等任务跑到中段截图 (有速度/百分比), 再等完成截完成态
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace WV2 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$dir = 'E:\Work\DeepSeek\afd-client\build\installer'

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    Start-Sleep -Seconds 1
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    $r = New-Object WV2.U32+RECT
    [WV2.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [WV2.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "$dir\v13u-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
}

# 8MB @ 64KB/250ms = 4 条连接各 ~0.25MB/s; 30s 时约 30%+
Start-Sleep -Seconds 35
Shot 'detail-mid'
# 完成还要 ~60s
Start-Sleep -Seconds 75
Shot 'detail-done2'
'STEP7 DONE'

# v13u_step1.ps1 - 前台确认 + 干净单击打开新建任务对话框
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace WQ -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$dir = 'E:\Work\DeepSeek\afd-client\build\installer'

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $proc) { throw "app not running" }
    Start-Sleep -Seconds 2
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    $r = New-Object WQ.U32+RECT
    [WQ.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [WQ.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "$dir\v13u-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
    return $hwnd
}

function Wait-Foreground([IntPtr]$hwnd) {
    for ($i = 0; $i -lt 12; $i++) {
        if ([WQ.U32]::GetForegroundWindow() -eq $hwnd) { return $true }
        [WQ.U32]::SetForegroundWindow($hwnd) | Out-Null
        Start-Sleep -Milliseconds 250
    }
    return [WQ.U32]::GetForegroundWindow() -eq $hwnd
}

function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy, [int]$clicks = 2) {
    if (-not (Wait-Foreground $hwnd)) { Write-Host "WARN: could not bring to foreground" }
    Start-Sleep -Milliseconds 250
    $r = New-Object WQ.U32+RECT
    [WQ.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [WQ.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 300
    # 首击可能只激活窗口 → 默认点两次; 开始下载等敏感按钮传 -Clicks 1
    for ($i = 0; $i -lt $clicks; $i++) {
        [WQ.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
        Start-Sleep -Milliseconds 90
        [WQ.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
        Start-Sleep -Milliseconds 400
    }
}

$installed = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'
$proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $proc) { Start-Process -FilePath $installed | Out-Null; Start-Sleep -Seconds 9 }
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
if ($proc.MainWindowHandle -eq [IntPtr]::Zero) {
    # 窗口藏在托盘 → 借单实例唤回
    Start-Process -FilePath $installed | Out-Null
    Start-Sleep -Seconds 4
}
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
"hwnd=$hwnd"

# 点「新建任务」(右上, 客户区 ~ (1038, 114))
Click-Client $hwnd 1038 114
Start-Sleep -Seconds 1
$h2 = Shot 'dlg-open'
"fg-after=$([WQ.U32]::GetForegroundWindow())"
'STEP1 DONE'

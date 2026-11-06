# v13_shots.ps1 - v0.13 UI 全场景截图 (主题/壁纸/导航坐标修正)
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace W9 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, UIntPtr i);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$dir = 'E:\Work\DeepSeek\afd-client\build\installer'
$installed = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'
$wallpaper = "$dir\test-wallpaper.png"

function Kill-App { Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force; Start-Sleep -Seconds 1 }
function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $proc) { throw "app not running: $name" }
    Start-Sleep -Seconds 2
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    if ($hwnd -eq [IntPtr]::Zero) { throw "no window" }
    $r = New-Object W9.U32+RECT
    [W9.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W9.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc); $g.Dispose()
    $out = "$dir\v13-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
    return $hwnd
}
function Click-Client([IntPtr]$hwnd, [int]$cx, [int]$cy) {
    $r = New-Object W9.U32+RECT
    [W9.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    [W9.U32]::SetCursorPos($r.Left + $cx, $r.Top + $cy) | Out-Null
    Start-Sleep -Milliseconds 350
    [W9.U32]::mouse_event(2, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 80
    [W9.U32]::mouse_event(4, 0, 0, 0, [UIntPtr]::Zero)
    Start-Sleep -Milliseconds 300
}
function Run-Cfg([string]$name, [string]$json, [scriptblock]$after) {
    Kill-App
    $cfg = Join-Path $env:TEMP ("afd-v13-" + $name + ".json")
    [IO.File]::WriteAllText($cfg, $json, [Text.UTF8Encoding]::new($false))
    $env:AFD_CLIENT_CONFIG = $cfg
    Start-Process -FilePath $installed | Out-Null
    Start-Sleep -Seconds 9
    & $after $name
    Kill-App
    Remove-Item Env:AFD_CLIENT_CONFIG
    Remove-Item $cfg -ErrorAction SilentlyContinue
}

# ---- 0. 重装 (确保截图跑的是最新构建) ----
Kill-App
$setup = "$dir\output\AFD-Client-Setup-v0.13.0.exe"
$p = Start-Process -FilePath $setup -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -PassThru
$p.WaitForExit()
Write-Host "reinstall exit=$($p.ExitCode)"

# ---- 1. 壁纸 + 玻璃 (默认暗色主题) ----
Run-Cfg 'wallpaper' ('{ "bg_image": "' + ($wallpaper -replace '\\', '/') + '", "bg_dim": 40 }') { param($n) Shot $n }
# ---- 2. 浅色主题 ----
Run-Cfg 'light' '{ "theme": "light" }' { param($n)
    $h = Shot $n
    Click-Client $h 44 262   # 设置
    Start-Sleep -Seconds 1
    Shot ($n + '-set')
}
# ---- 3. 纯黑 ----
Run-Cfg 'black' '{ "theme": "black" }' { param($n) Shot $n }
# ---- 4. 自定义 RGB (暗紫) ----
Run-Cfg 'custom' '{ "theme": "custom", "theme_rgb": "38,26,64" }' { param($n) Shot $n }
# ---- 5. 真实配置: 历史页 + 设置页 (坐标修正 x=44) ----
Kill-App
Start-Process -FilePath $installed | Out-Null
Start-Sleep -Seconds 9
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$h = $proc.MainWindowHandle
Click-Client $h 44 210
Start-Sleep -Seconds 1
Shot 'hist'
Click-Client $h 44 262
Start-Sleep -Seconds 1
Shot 'set'
'V13 SHOTS DONE'

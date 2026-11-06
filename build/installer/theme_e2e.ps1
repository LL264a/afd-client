# theme_e2e.ps1 - v0.11.0 reinstall + 3 theme scenarios screenshot verification
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace W4 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
$setup = 'E:\Work\DeepSeek\afd-client\build\installer\output\AFD-Client-Setup-v0.11.0.exe'
$exe = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'   # the installed one
$wallpaper = 'E:\Work\DeepSeek\afd-client\build\installer\test-wallpaper.png'

function Kill-App { Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force; Start-Sleep -Seconds 1 }

function Shot([string]$name) {
    $proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $proc) { throw "app not running: $name" }
    Start-Sleep -Seconds 3
    $proc.Refresh()
    $hwnd = $proc.MainWindowHandle
    if ($hwnd -eq [IntPtr]::Zero) { throw "no window: $name" }
    # PrintWindow(PW_RENDERFULLCONTENT=2): 抓窗口自身表面, 被其它窗口遮挡也能抓全
    $r = New-Object W4.U32+RECT
    [W4.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
    $w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
    $bmp = New-Object System.Drawing.Bitmap($w, $h)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $hdc = $g.GetHdc()
    [W4.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
    $g.ReleaseHdc($hdc)
    $g.Dispose()
    $out = "E:\Work\DeepSeek\afd-client\build\installer\theme-$name.png"
    $bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "shot $out"
}

function Run-Scenario([string]$name, [string]$json) {
    Kill-App
    $cfg = Join-Path $env:TEMP ("afd-theme-" + $name + ".json")
    [IO.File]::WriteAllText($cfg, $json, [Text.UTF8Encoding]::new($false))
    $env:AFD_CLIENT_CONFIG = $cfg
    Start-Process -FilePath $exe | Out-Null
    Start-Sleep -Seconds 8
    Shot $name
    Kill-App
    Remove-Item Env:AFD_CLIENT_CONFIG
    Remove-Item $cfg -ErrorAction SilentlyContinue
}

# ---- 0. 关掉用户正在跑的 v0.10.0, 静默重装 v0.11.0 ----
Kill-App
$p = Start-Process -FilePath $setup -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -PassThru
$p.WaitForExit()
"reinstall exit code: $($p.ExitCode)"
$installedExe = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'
"installed mtime: $((Get-Item $installedExe).LastWriteTime)"

# ---- 1. 白色主题 + 壁纸 (路径用正斜杠 —— JSON 合法, 也是 SetBGImage 归一化的存储形态) ----
Run-Scenario 'light-bg' ('{ "theme": "light", "bg_image": "' + ($wallpaper -replace '\\', '/') + '", "bg_dim": 35 }')
# ---- 2. 自定义 RGB (蓝) ----
Run-Scenario 'custom-rgb' '{ "theme": "custom", "theme_rgb": "32,80,160" }'
# ---- 3. 纯黑 ----
Run-Scenario 'black' '{ "theme": "black" }'

'ALL SCENARIOS DONE'

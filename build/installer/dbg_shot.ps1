# dbg_shot.ps1 - launch app with a minimal theme config, PrintWindow screenshot
param(
    [string]$ExePath,
    [string]$CfgJson = '{ "theme": "light" }',
    [string]$OutName = 'dbg-theme'
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace W6 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
"@
if (-not $ExePath) { $ExePath = 'E:\Work\DeepSeek\afd-client\build\bin\afd-client.exe' }

Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1
$cfg = Join-Path $env:TEMP 'afd-dbg-theme.json'
[IO.File]::WriteAllText($cfg, $CfgJson, [Text.UTF8Encoding]::new($false))
$env:AFD_CLIENT_CONFIG = $cfg
Start-Process -FilePath $ExePath | Out-Null
Start-Sleep -Seconds 9
$proc = Get-Process afd-client | Select-Object -First 1
$proc.Refresh()
$hwnd = $proc.MainWindowHandle
$r = New-Object W6.U32+RECT
[W6.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
$w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
$bmp = New-Object System.Drawing.Bitmap($w, $h)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$hdc = $g.GetHdc()
[W6.U32]::PrintWindow($hwnd, $hdc, 2) | Out-Null
$g.ReleaseHdc($hdc); $g.Dispose()
$out = "E:\Work\DeepSeek\afd-client\build\installer\$OutName.png"
$bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png); $bmp.Dispose()
Write-Host "shot $out"
Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
Remove-Item Env:AFD_CLIENT_CONFIG

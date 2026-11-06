# launch_and_shot.ps1 - 启动已安装版客户端, 置前台, 截窗口图
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace W3 -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
public struct RECT { public int Left; public int Top; public int Right; public int Bottom; }
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr h, int cmd);
"@

# 找已安装版的进程路径, 没跑就拉起
$installed = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'
$proc = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
if ($proc) {
    "already running: pid=$($proc.Id) path=[$($proc.Path)]"
    if ($proc.Path -ne $installed) { "WARN: running instance is NOT the installed copy ($($proc.Path))" }
} else {
    $proc = Start-Process -FilePath $installed -PassThru
    "launched: pid=$($proc.Id) path=[$installed]"
    Start-Sleep -Seconds 8
}

$proc.Refresh()
$hwnd = $proc.MainWindowHandle
"hwnd=$hwnd"
if ($hwnd -eq [IntPtr]::Zero) { throw 'no main window' }
[W3.U32]::ShowWindow($hwnd, 9) | Out-Null   # SW_RESTORE (万一在托盘里藏着)
[W3.U32]::SetForegroundWindow($hwnd) | Out-Null
Start-Sleep -Seconds 2

$r = New-Object W3.U32+RECT
[W3.U32]::GetWindowRect($hwnd, [ref]$r) | Out-Null
$w = $r.Right - $r.Left; $h = $r.Bottom - $r.Top
"window rect: $($r.Left),$($r.Top) ${w}x${h}"

$bmp = New-Object System.Drawing.Bitmap($w, $h)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.CopyFromScreen($r.Left, $r.Top, 0, 0, (New-Object System.Drawing.Size($w, $h)))
$g.Dispose()
$out = 'E:\Work\DeepSeek\afd-client\build\installer\client-shot.png'
$bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
$bmp.Dispose()
"saved $out"

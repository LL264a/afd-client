# gen_wallpaper.ps1 - generate a colorful gradient test wallpaper (1600x1000)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
$W = 1600; $H = 1000
$bmp = New-Object System.Drawing.Bitmap($W, $H)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::AntiAlias
# diagonal gradient
$grad = New-Object System.Drawing.Drawing2D.LinearGradientBrush(
    (New-Object System.Drawing.Point(0, 0)), (New-Object System.Drawing.Point($W, $H)),
    [System.Drawing.Color]::FromArgb(255, 88, 60, 180),
    [System.Drawing.Color]::FromArgb(255, 30, 160, 190))
$g.FillRectangle($grad, 0, 0, $W, $H)
# decorative circles
$rnd = New-Object System.Random(7)
for ($i = 0; $i -lt 40; $i++) {
    $x = $rnd.Next($W); $y = $rnd.Next($H); $r = $rnd.Next(30, 220)
    $alpha = $rnd.Next(20, 70)
    $b = New-Object System.Drawing.SolidBrush([System.Drawing.Color]::FromArgb($alpha, 255, 255, 255))
    $g.FillEllipse($b, $x - $r, $y - $r, 2 * $r, 2 * $r)
    $b.Dispose()
}
$out = 'E:\Work\DeepSeek\afd-client\build\installer\test-wallpaper.png'
$bmp.Save($out, [System.Drawing.Imaging.ImageFormat]::Png)
$g.Dispose(); $bmp.Dispose(); $grad.Dispose()
Write-Host "OK $out"

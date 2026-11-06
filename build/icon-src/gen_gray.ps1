# gen_gray.ps1 - gray (idle/paused) tray icon variant, same arrow design as c1
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing

$outDir = 'E:\Work\DeepSeek\afd-client\build\icon-src\candidates'
$S = 1024

function New-RoundPath([single]$x, [single]$y, [single]$w, [single]$h, [single]$r) {
    $p = [System.Drawing.Drawing2D.GraphicsPath]::new()
    $d = 2 * $r
    $p.AddArc($x, $y, $d, $d, 180, 90)
    $p.AddArc($x + $w - $d, $y, $d, $d, 270, 90)
    $p.AddArc($x + $w - $d, $y + $h - $d, $d, $d, 0, 90)
    $p.AddArc($x, $y + $h - $d, $d, $d, 90, 90)
    $p.CloseFigure()
    return $p
}
function Fill-RoundRect($g, [single]$x, [single]$y, [single]$w, [single]$h, [single]$r, $brush) {
    $p = New-RoundPath $x $y $w $h $r
    $g.FillPath($brush, $p); $p.Dispose()
}
function New-Solid([string]$hex) {
    return [System.Drawing.SolidBrush]::new([System.Drawing.ColorTranslator]::FromHtml($hex))
}
function Arrow-Polygon {
    return @(
        [System.Drawing.PointF]::new(452, 168),
        [System.Drawing.PointF]::new(572, 168),
        [System.Drawing.PointF]::new(572, 424),
        [System.Drawing.PointF]::new(678, 424),
        [System.Drawing.PointF]::new(512, 632),
        [System.Drawing.PointF]::new(346, 424),
        [System.Drawing.PointF]::new(452, 424)
    )
}

$bmp = [System.Drawing.Bitmap]::new($S, $S)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::AntiAlias
$g.PixelOffsetMode = [System.Drawing.Drawing2D.PixelOffsetMode]::HighQuality

$bg1 = [System.Drawing.ColorTranslator]::FromHtml('#4A5162')
$bg2 = [System.Drawing.ColorTranslator]::FromHtml('#2B3140')
$bg = [System.Drawing.Drawing2D.LinearGradientBrush]::new(
    [System.Drawing.Point]::new(0, 0), [System.Drawing.Point]::new(0, $S), $bg1, $bg2)
Fill-RoundRect $g 0 0 $S $S 230 $bg
$grey = New-Solid '#C3CAD6'
$pts = @(Arrow-Polygon)
$g.FillPolygon($grey, $pts)
Fill-RoundRect $g 342 702 340 78 39 $grey
$g.Dispose(); $bg.Dispose(); $grey.Dispose()
$path = Join-Path $outDir 'tray-gray.png'
$bmp.Save($path, [System.Drawing.Imaging.ImageFormat]::Png)
$bmp.Dispose()
Write-Host "OK $path"

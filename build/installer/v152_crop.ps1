# v152_crop.ps1 - 裁剪关键区域放大 + 采样像素颜色
$ErrorActionPreference = 'Continue'
Add-Type -AssemblyName System.Drawing
$src = [System.Drawing.Bitmap]::FromFile("E:\Work\DeepSeek\afd-client\build\installer\v152-dl.png")
function CropZoom([string]$name, [int]$x, [int]$y, [int]$w, [int]$h, [int]$zoom) {
    $bmp = New-Object System.Drawing.Bitmap($w * $zoom, $h * $zoom)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $g.InterpolationMode = [System.Drawing.Drawing2D.InterpolationMode]::NearestNeighbor
    $g.DrawImage($src, (New-Object System.Drawing.Rectangle(0, 0, $w * $zoom, $h * $zoom)),
                 (New-Object System.Drawing.Rectangle($x, $y, $w, $h)), [System.Drawing.GraphicsUnit]::Pixel)
    $g.Dispose()
    $bmp.Save("E:\Work\DeepSeek\afd-client\build\installer\v152-$name.png", [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "crop $name ok"
}
function Px([string]$label, [int]$x, [int]$y) {
    $c = $src.GetPixel($x, $y)
    Write-Host ("{0} @({1},{2}) = R{3} G{4} B{5}" -f $label, $x, $y, $c.R, $c.G, $c.B)
}
CropZoom 'titlebar' 0 0 560 44 2
CropZoom 'side' 0 44 76 280 3
CropZoom 'chips' 100 155 620 45 2
Px 'titlebar-bg' 600 22
Px 'titlebar-text-zone' 60 22
Px 'side-bg' 20 210
Px 'side-bg2' 60 240
Px 'chip-quan' 424 178
Px 'chip-done' 573 178
Px 'viewhead-bg' 700 122
Px 'empty-card' 560 380
$src.Dispose()
'CROP DONE'

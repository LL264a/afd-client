# gen_candidates.ps1 — AFD 客户端图标候选生成 (PowerShell + GDI+, 1024x1024 PNG)
# 用法: powershell -NoProfile -ExecutionPolicy Bypass -File gen_candidates.ps1
# 产物: build/icon-src/candidates/*.png
# 注意: 本文件含中文注释, 必须保存为 UTF-8 with BOM (PowerShell 5.1 无 BOM 会按 GBK 误读)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing

$outDir = Join-Path $PSScriptRoot 'candidates'
New-Item -ItemType Directory -Force -Path $outDir | Out-Null

$S = 1024

function New-Canvas {
    $bmp = [System.Drawing.Bitmap]::new($S, $S)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::AntiAlias
    $g.TextRenderingHint = [System.Drawing.Text.TextRenderingHint]::AntiAliasGridFit
    $g.PixelOffsetMode = [System.Drawing.Drawing2D.PixelOffsetMode]::HighQuality
    return @($bmp, $g)
}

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
    $g.FillPath($brush, $p)
    $p.Dispose()
}

# Clip-Round: 把裁剪区设为圆角矩形 (后续 FillRectangle 不越出圆角), 用完记得 ResetClip
function Clip-Round($g, [single]$x, [single]$y, [single]$w, [single]$h, [single]$r) {
    $p = New-RoundPath $x $y $w $h $r
    $g.SetClip($p)
    $p.Dispose()
}

function New-Brush([string]$hex1, [string]$hex2) {
    $c1 = [System.Drawing.ColorTranslator]::FromHtml($hex1)
    $c2 = [System.Drawing.ColorTranslator]::FromHtml($hex2)
    return [System.Drawing.Drawing2D.LinearGradientBrush]::new(
        [System.Drawing.Point]::new(0, 0), [System.Drawing.Point]::new(0, $S), $c1, $c2)
}

function New-Solid([string]$hex) {
    return [System.Drawing.SolidBrush]::new([System.Drawing.ColorTranslator]::FromHtml($hex))
}

function Save-Png($bmp, [string]$name) {
    $path = Join-Path $outDir $name
    $bmp.Save($path, [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
    Write-Host "OK $path"
}

# 经典下载箭头剪影 (杆 + 三角头)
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

# Draw-Arrow: 以画布中心 (512,512) 为基准缩放, 再平移 (dx,dy)
function Draw-Arrow($g, $brush, [single]$dx = 0, [single]$dy = 0, [single]$scale = 1.0) {
    $pts = @()
    foreach ($pt in (Arrow-Polygon)) {
        $pts += [System.Drawing.PointF]::new(
            512 + (($pt.X - 512) * $scale) + $dx,
            512 + (($pt.Y - 512) * $scale) + $dy)
    }
    $g.FillPolygon($brush, $pts)
    # 托盘条
    $barW = 340 * $scale
    $barX = 512 - ($barW / 2) + $dx
    $barY = 512 + ((702 - 512) * $scale) + $dy
    Fill-RoundRect $g $barX $barY $barW (78 * $scale) (39 * $scale) $brush
}

# ---------- ① arrow-pro: 蓝底白箭头 (现有方案的精修版) ----------
$bmp, $g = New-Canvas
$bg = New-Brush '#6C9BF5' '#3B63DC'
Fill-RoundRect $g 0 0 $S $S 230 $bg
# 底部轻微加深 (裁剪在圆角内, 且笔刷范围与填充矩形一致, 不产生平铺横纹)
$shade = [System.Drawing.Drawing2D.LinearGradientBrush]::new(
    [System.Drawing.Rectangle]::new(0, 700, $S, 324),
    [System.Drawing.Color]::FromArgb(0, 0, 0, 0), [System.Drawing.Color]::FromArgb(50, 10, 26, 84),
    [System.Drawing.Drawing2D.LinearGradientMode]::Vertical)
Clip-Round $g 0 0 $S $S 230
$g.FillRectangle($shade, 0, 700, $S, 324)
$g.ResetClip()
# 箭头投影
$shadow = New-Solid '#1D3FA8'
Draw-Arrow $g $shadow 0 14
# 白色箭头
$white = New-Solid '#FFFFFF'
Draw-Arrow $g $white 0 0
$bg.Dispose(); $shade.Dispose(); $shadow.Dispose(); $white.Dispose()
Save-Png $bmp 'c1-arrow-pro.png'

# ---------- ② letter-a: 字母 A 徽标 ----------
$bmp, $g = New-Canvas
$bg = New-Brush '#1C2544' '#0E1428'
Fill-RoundRect $g 0 0 $S $S 230 $bg
$font = [System.Drawing.Font]::new('Segoe UI', 560, [System.Drawing.FontStyle]::Bold, [System.Drawing.GraphicsUnit]::Pixel)
$grad = [System.Drawing.Drawing2D.LinearGradientBrush]::new(
    [System.Drawing.Point]::new(0, 150), [System.Drawing.Point]::new(0, 800),
    [System.Drawing.ColorTranslator]::FromHtml('#FFFFFF'), [System.Drawing.ColorTranslator]::FromHtml('#9DBBF2'))
$sf = [System.Drawing.StringFormat]::new()
$sf.Alignment = [System.Drawing.StringAlignment]::Center
$sf.LineAlignment = [System.Drawing.StringAlignment]::Center
$g.DrawString('A', $font, $grad, [System.Drawing.RectangleF]::new(0, -60, $S, $S), $sf)
# 品牌蓝点缀 (托盘条同款, 保留一点"下载"的识别度)
$accent = New-Solid '#5B8DEF'
Fill-RoundRect $g 392 830 240 60 30 $accent
$bg.Dispose(); $grad.Dispose(); $accent.Dispose()
Save-Png $bmp 'c2-letter-a.png'

# ---------- ③ a-arrow: A + 下载箭头融合 ----------
$bmp, $g = New-Canvas
$bg = New-Brush '#1C2544' '#0E1428'
Fill-RoundRect $g 0 0 $S $S 230 $bg
$font = [System.Drawing.Font]::new('Segoe UI', 330, [System.Drawing.FontStyle]::Bold, [System.Drawing.GraphicsUnit]::Pixel)
$white = New-Solid '#FFFFFF'
# A 居中偏上 (矩形中心 y=300)
$g.DrawString('A', $font, $white, [System.Drawing.RectangleF]::new(0, 40, $S, 520), $sf)
# 蓝色下载箭头 (居中缩放, 压在下半部)
$arrowBlue = New-Solid '#5B8DEF'
Draw-Arrow $g $arrowBlue 0 150 0.6
$bg.Dispose(); $arrowBlue.Dispose(); $white.Dispose()
Save-Png $bmp 'c3-a-arrow.png'

# ---------- ④ link: 链接 / 链条 (两环互扣) ----------
$bmp, $g = New-Canvas
$bg = New-Brush '#1C2544' '#0E1428'
Fill-RoundRect $g 0 0 $S $S 230 $bg
$c1 = [System.Drawing.ColorTranslator]::FromHtml('#8FB4F8')
$c2 = [System.Drawing.ColorTranslator]::FromHtml('#4C7BE8')
$penA = [System.Drawing.Pen]::new($c1, 84)
$penB = [System.Drawing.Pen]::new($c2, 84)
$round = [System.Drawing.Drawing2D.LineCap]::Round
$penA.StartCap = $round; $penA.EndCap = $round
$penB.StartCap = $round; $penB.EndCap = $round
$stadiumW = 360; $stadiumH = 200; $rr = 100
# 环 B (右下, 先画在下层) — 两环中心距 < 环长, 端部互相扣住
$g.ResetTransform()
$g.TranslateTransform(608, 608); $g.RotateTransform(-45)
$pb = New-RoundPath (-$stadiumW / 2) (-$stadiumH / 2) $stadiumW $stadiumH $rr
$g.DrawPath($penB, $pb); $pb.Dispose()
# 环 A (左上, 后画压在上层)
$g.ResetTransform()
$g.TranslateTransform(416, 416); $g.RotateTransform(-45)
$pa = New-RoundPath (-$stadiumW / 2) (-$stadiumH / 2) $stadiumW $stadiumH $rr
$g.DrawPath($penA, $pa); $pa.Dispose()
$g.ResetTransform()
$bg.Dispose(); $penA.Dispose(); $penB.Dispose()
Save-Png $bmp 'c4-link.png'

# ---------- ⑤ converge: 多流汇聚箭头 ----------
$bmp, $g = New-Canvas
$bg = New-Brush '#6C9BF5' '#3B63DC'
Fill-RoundRect $g 0 0 $S $S 230 $bg
$white = New-Solid '#FFFFFF'
# 三条汇流 (圆头粗线, 从顶部向中间聚拢)
$segs = @(
    @(282, 190, 434, 400),
    @(512, 168, 512, 400),
    @(742, 190, 590, 400)
)
foreach ($seg in $segs) {
    $pen = [System.Drawing.Pen]::new($white, 96)
    $pen.StartCap = $round; $pen.EndCap = $round
    $g.DrawLine($pen, [single]$seg[0], [single]$seg[1], [single]$seg[2], [single]$seg[3])
    $pen.Dispose()
}
# 汇聚后的箭头头 + 托盘条
$headPts = @(
    [System.Drawing.PointF]::new(348, 408),
    [System.Drawing.PointF]::new(676, 408),
    [System.Drawing.PointF]::new(512, 626)
)
$g.FillPolygon($white, $headPts)
Fill-RoundRect $g 356 702 312 78 39 $white
$bg.Dispose(); $white.Dispose()
Save-Png $bmp 'c5-converge.png'

Write-Host 'DONE'

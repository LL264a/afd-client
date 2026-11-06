# gen_preview.ps1 — 生成图标候选预览 fragment (base64 内嵌 PNG)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing

$dir = 'E:\Work\DeepSeek\afd-client\build\icon-src\candidates'
$out = 'C:\Users\ll264\.zcode\v2\visualizations\e24ec842f9f8c5c62d538c5484d5eff74a57e4ef49e5ea4bddbcd076c3efb592\icon-candidates.html'

function B64([string]$name) {
    $b = [IO.File]::ReadAllBytes((Join-Path $dir $name))
    return [Convert]::ToBase64String($b)
}

$items = @(
    @{ key = 'c0'; file = 'c0-wails-w.png';    num = '现状'; title = 'Wails 默认 W'; desc = '当前所有版本嵌的都是它 — Wails 框架 logo, 与产品无关。根因: build/windows/icon.ico 是初版从默认 logo 生成的, 之后换掉的 appicon.png 一直没被重新打包。' },
    @{ key = 'c1'; file = 'c1-arrow-pro.png';  num = '方案①'; title = '蓝底下载箭头 · 精修版'; desc = '你 11-04 放进仓库的那版箭头的精修: 渐变底 + 投影 + 托盘条。下载语义最直白, 小尺寸识别度最好。' },
    @{ key = 'c2'; file = 'c2-letter-a.png';   num = '方案②'; title = '字母 A 徽标'; desc = '暗夜蓝底 + 渐变白 A, 底部品牌蓝短条保留一点下载属性。偏品牌向, 简洁耐看。' },
    @{ key = 'c3'; file = 'c3-a-arrow.png';    num = '方案③'; title = 'A + 下载箭头'; desc = '白 A 压蓝色箭头, 品牌名和功能语义都要。信息量最大, 16px 下会略挤。' },
    @{ key = 'c4'; file = 'c4-link.png';       num = '方案④'; title = '链接 / 链环'; desc = '两环互扣 — 对应"多源聚合下载"的产品内核, 也符合你提到的"链接图标"方向。' },
    @{ key = 'c5'; file = 'c5-converge.png';   num = '方案⑤'; title = '多流汇聚箭头'; desc = '三条流汇成一个下载箭头 — 多源分段并发下载的视觉隐喻, 与产品机制最贴。' }
)

$cards = ''
foreach ($it in $items) {
    $b = B64 $it.file
    $cards += @"
    <div class="cand">
      <div class="stage">
        <img class="i-lg" src="data:image/png;base64,$b" alt="$($it.title)">
        <div class="smallrow">
          <img class="i-md" src="data:image/png;base64,$b" alt="">
          <img class="i-sm" src="data:image/png;base64,$b" alt="">
          <img class="i-xs" src="data:image/png;base64,$b" alt="">
        </div>
      </div>
      <h3>$($it.num) · $($it.title)</h3>
      <p>$($it.desc)</p>
    </div>
"@
}

$html = @"
<div id="afd-icons">
  <h2>AFD 客户端图标候选</h2>
  <p class="hint">每张卡片从左到右: 168px / 64px / 32px / 16px — 小尺寸下依然认得出才是好图标。选定后我会生成多尺寸 ICO 替换 Wails 默认 W。</p>
  <div class="grid">
$cards
  </div>
</div>
<style>
#afd-icons { font-family: inherit; color: var(--foreground); }
#afd-icons h2 { font-size: 16px; margin: 0 0 4px; }
#afd-icons .hint { color: var(--muted-foreground); font-size: 12px; margin: 0 0 14px; }
#afd-icons .grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 12px; }
#afd-icons .cand { background: var(--card); border: 1px solid var(--border); border-radius: 10px; padding: 14px; }
#afd-icons .stage { background: var(--muted); border-radius: 8px; padding: 14px 12px 10px; display: flex; flex-direction: column; align-items: center; gap: 10px; }
#afd-icons .i-lg { width: 168px; height: 168px; }
#afd-icons .smallrow { display: flex; align-items: flex-end; gap: 14px; }
#afd-icons .i-md { width: 64px; height: 64px; }
#afd-icons .i-sm { width: 32px; height: 32px; }
#afd-icons .i-xs { width: 16px; height: 16px; }
#afd-icons h3 { font-size: 13px; font-weight: 500; margin: 10px 0 4px; }
#afd-icons p { font-size: 12px; color: var(--muted-foreground); margin: 0; line-height: 1.5; }
</style>
"@

[IO.File]::WriteAllText($out, $html, [Text.UTF8Encoding]::new($false))
Write-Host "OK $out ($([Math]::Round((Get-Item $out).Length/1KB)) KB)"

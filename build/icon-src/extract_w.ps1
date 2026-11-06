# extract_w.ps1 - pull the embedded PNG frame (current Wails W) out of icon.ico
$ErrorActionPreference = 'Stop'
$src = 'E:\Work\DeepSeek\afd-client\build\windows\icon.ico'
$out = 'E:\Work\DeepSeek\afd-client\build\icon-src\candidates\c0-wails-w.png'
$bytes = [IO.File]::ReadAllBytes($src)
$sig = [byte[]](0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A)
$start = -1
for ($i = 0; $i -le $bytes.Length - 8; $i++) {
    $ok = $true
    for ($j = 0; $j -lt 8; $j++) { if ($bytes[$i + $j] -ne $sig[$j]) { $ok = $false; break } }
    if ($ok) { $start = $i; break }
}
if ($start -lt 0) { Write-Host 'no PNG frame found'; exit 1 }
# cut at the IEND chunk (type AE 42 60 82, then 4-byte CRC)
$end = $bytes.Length
for ($i = $start; $i -le $bytes.Length - 4; $i++) {
    if ($bytes[$i] -eq 0xAE -and $bytes[$i + 1] -eq 0x42 -and $bytes[$i + 2] -eq 0x60 -and $bytes[$i + 3] -eq 0x82) {
        $end = $i + 8  # type(4) + crc(4)
        break
    }
}
$len = $end - $start
$buf = New-Object byte[] $len
[Array]::Copy($bytes, $start, $buf, 0, $len)
[IO.File]::WriteAllBytes($out, $buf)
Write-Host "saved $out ($len bytes)"

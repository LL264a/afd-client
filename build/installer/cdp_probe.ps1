# cdp_probe.ps1 - launch app with CDP enabled, probe live DOM theme state
$ErrorActionPreference = 'Stop'
$exe = Join-Path $env:LOCALAPPDATA 'Programs\afd-client\afd-client.exe'

Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1

$cfg = Join-Path $env:TEMP 'afd-cdp-probe.json'
[IO.File]::WriteAllText($cfg, '{ "theme": "light" }', [Text.UTF8Encoding]::new($false))
$env:AFD_CLIENT_CONFIG = $cfg
$env:WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS = '--remote-debugging-port=9223'
Start-Process -FilePath $exe | Out-Null
Start-Sleep -Seconds 9

# find page target
$targets = Invoke-RestMethod 'http://127.0.0.1:9223/json/list' -ErrorAction Stop
$page = $targets | Where-Object { $_.type -eq 'page' } | Select-Object -First 1
if (-not $page) { throw 'no page target' }
"target: $($page.title)  url=$($page.url)"
$wsUrl = $page.webSocketDebuggerUrl

# evaluate JS via CDP
$ws = New-Object System.Net.WebSockets.ClientWebSocket
$ws.ConnectAsync([Uri]$wsUrl, [Threading.CancellationToken]::None).Wait()
$expr = 'JSON.stringify({theme: document.body.dataset.theme, bodyBg: getComputedStyle(document.body).backgroundColor, ver: (document.getElementById("app-ver")||{}).textContent, hasSt: !!window.go})'
$send = @{ id = 1; method = 'Runtime.evaluate'; params = @{ expression = $expr; returnByValue = $true } } | ConvertTo-Json -Depth 5 -Compress
$bytes = [Text.Encoding]::UTF8.GetBytes($send)
$ws.SendAsync([ArraySegment[byte]]::new($bytes), [System.Net.WebSockets.WebSocketMessageType]::Text, $true, [Threading.CancellationToken]::None).Wait()

$buf = New-Object byte[] (1MB)
$seg = [ArraySegment[byte]]::new($buf)
$all = New-Object System.IO.MemoryStream
while ($true) {
    $r = $ws.ReceiveAsync($seg, [Threading.CancellationToken]::None).Result
    if ($r.MessageType -eq [System.Net.WebSockets.WebSocketMessageType]::Close) { break }
    $all.Write($buf, 0, $r.Count)
    if ($r.EndOfMessage) { break }
}
$resp = [Text.Encoding]::UTF8.GetString($all.ToArray())
"CDP response: $resp"

Get-Process afd-client -ErrorAction SilentlyContinue | Stop-Process -Force
Remove-Item Env:AFD_CLIENT_CONFIG
Remove-Item Env:WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS
Remove-Item $cfg -ErrorAction SilentlyContinue
'done'

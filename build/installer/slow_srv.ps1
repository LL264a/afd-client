# slow_srv.ps1 - 慢速流式下载服务器 (47912): 探测秒回, 真实抓取 64KB/250ms 匀速流出 8MB
$ErrorActionPreference = 'Stop'
$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 47912)
$listener.Start()
Write-Host "listening 47912"
$size = 8MB
try {
    while ($true) {
        $client = $listener.AcceptTcpClient()
        try {
            $s = $client.GetStream()
            $s.ReadTimeout = 8000; $s.WriteTimeout = 8000
            $buf = New-Object byte[] 8192
            $sb = New-Object System.Text.StringBuilder
            do {
                $n = $s.Read($buf, 0, $buf.Length)
                if ($n -le 0) { break }
                [void]$sb.Append([Text.Encoding]::ASCII.GetString($buf, 0, $n))
                $req = $sb.ToString()
            } while (-not ($req -match "`r`n`r`n"))
            $req = $sb.ToString()
            $first = ($req -split "`r`n")[0]
            if ($first -match '^HEAD') {
                $hdr = "HTTP/1.1 206 Partial Content`r`nContent-Range: bytes 0-$(($size-1))/$size`r`nContent-Length: $size`r`nAccept-Ranges: bytes`r`nConnection: close`r`n`r`n"
                $b = [Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($b, 0, $b.Length)
            } elseif ($first -match '^GET' -and $req -match 'Range: bytes=0-0\r?') {
                $hdr = "HTTP/1.1 206 Partial Content`r`nContent-Range: bytes 0-0/$size`r`nContent-Length: 1`r`nConnection: close`r`n`r`n0"
                $b = [Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($b, 0, $b.Length)
            } else {
                # 真实抓取: 206 + 匀速流出
                $hdr = "HTTP/1.1 206 Partial Content`r`nContent-Range: bytes 0-$(($size-1))/$size`r`nContent-Length: $size`r`nAccept-Ranges: bytes`r`nConnection: close`r`n`r`n"
                $b = [Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($b, 0, $b.Length)
                $chunk = New-Object byte[] 65536
                $sent = 0
                while ($sent -lt $size) {
                    $n = [Math]::Min(65536, $size - $sent)
                    $s.Write($chunk, 0, $n)
                    $sent += $n
                    Start-Sleep -Milliseconds 250
                }
            }
        } finally { $client.Close() }
    }
} finally { $listener.Stop() }

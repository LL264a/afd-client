# fail_srv.ps1 - probe-OK / fetch-fail HTTP server (TcpListener, no URLACL)
# HEAD or Range bytes=0-0 -> 206 (probe passes, size=1MB); real fetch -> 500 (task fails)
$ErrorActionPreference = 'Stop'
$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 47911)
$listener.Start()
Write-Host "listening 47911"
$size = 1048576
try {
    while ($true) {
        $client = $listener.AcceptTcpClient()
        try {
            $s = $client.GetStream()
            $s.ReadTimeout = 5000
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
            $respBody = ''
            if ($first -match '^HEAD') {
                $hdr = "HTTP/1.1 206 Partial Content`r`nContent-Range: bytes 0-$(($size-1))/$size`r`nContent-Length: $size`r`nAccept-Ranges: bytes`r`nConnection: close`r`n`r`n"
                $b = [Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($b, 0, $b.Length)
            } elseif ($first -match '^GET' -and $req -match 'Range: bytes=0-0\r?') {
                $hdr = "HTTP/1.1 206 Partial Content`r`nContent-Range: bytes 0-0/$size`r`nContent-Length: 1`r`nConnection: close`r`n`r`n0"
                $b = [Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($b, 0, $b.Length)
            } else {
                $hdr = "HTTP/1.1 500 Internal Server Error`r`nContent-Length: 0`r`nConnection: close`r`n`r`n"
                $b = [Text.Encoding]::ASCII.GetBytes($hdr)
                $s.Write($b, 0, $b.Length)
            }
        } finally { $client.Close() }
    }
} finally { $listener.Stop() }

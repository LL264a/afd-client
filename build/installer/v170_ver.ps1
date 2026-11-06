$v = [System.Diagnostics.FileVersionInfo]::GetVersionInfo("$env:LOCALAPPDATA\Programs\afd-client\afd-client.exe").ProductVersion
Write-Host "installed: $v"
$p = Get-Process afd-client -ErrorAction SilentlyContinue
Write-Host "running: $([bool]$p)"

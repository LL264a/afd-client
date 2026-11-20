$ErrorActionPreference = 'Stop'
$setup = Join-Path $PSScriptRoot 'output/AFD-Client-Setup-v0.37.0.exe'
$dir = Join-Path $env:TEMP 'afd-e2e-370'
if (Test-Path $dir) { Remove-Item -Recurse -Force $dir }
$p = Start-Process -FilePath $setup -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES',"/NORESTART","/DIR=$dir" -Wait -PassThru
"install exit: $($p.ExitCode)"
if ($p.ExitCode -ne 0) { throw 'installer failed' }
$exe = Join-Path $dir 'afd-client.exe'
if (-not (Test-Path $exe)) { throw 'exe missing' }
"installed: $((Get-Item $exe).Length) bytes"
$out = & reg.exe query 'HKCU\Software\Classes\afd\shell\open\command' 2>&1 | Out-String
if ($out -notmatch 'afd-client') { throw 'afd protocol not registered (64-bit view)' }
'afd protocol registered (64-bit view) OK'
$p2 = Start-Process -FilePath (Join-Path $dir 'unins000.exe') -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -Wait -PassThru
"uninstall exit: $($p2.ExitCode)"
Start-Sleep -Seconds 1
if (Test-Path $exe) { throw 'uninstall left exe' }
'OK - e2e passed: install / registry / uninstall'
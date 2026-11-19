$ErrorActionPreference = 'Stop'
$setup = Join-Path $PSScriptRoot 'output/AFD-Client-Setup-v0.36.2.exe'
$dir = Join-Path $env:TEMP 'afd-e2e-sandbox'
if (Test-Path $dir) { Remove-Item -Recurse -Force $dir }
$p = Start-Process -FilePath $setup -ArgumentList "/VERYSILENT","/SUPPRESSMSGBOXES","/NORESTART","/DIR=`"$dir`"" -Wait -PassThru
"install exit: $($p.ExitCode)"
if ($p.ExitCode -ne 0) { throw "installer failed: $($p.ExitCode)" }
$exe = Join-Path $dir "afd-client.exe"
if (-not (Test-Path $exe)) { throw "afd-client.exe missing" }
"installed version: $((Get-Item $exe).VersionInfo.ProductVersion)"
Add-Type -AssemblyName System.Drawing
$i = [System.Drawing.Icon]::ExtractAssociatedIcon($exe)
"icon: $($i.Width)x$($i.Height)"
$p2 = Start-Process -FilePath (Join-Path $dir "unins000.exe") -ArgumentList "/VERYSILENT","/SUPPRESSMSGBOXES","/NORESTART" -Wait -PassThru
"uninstall exit: $($p2.ExitCode)"
Start-Sleep -Seconds 1
if (Test-Path $exe) { throw "uninstall left exe behind" }
"OK - e2e install/uninstall loop passed"
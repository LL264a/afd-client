# hit_probe.ps1 - 查屏幕落点 (1438,270) 处的窗口归属
Add-Type -AssemblyName System.Drawing
Add-Type -Namespace WV -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr WindowFromPoint(POINT p);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern IntPtr GetAncestor(IntPtr h, uint f);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern int GetWindowText(IntPtr h, System.Text.StringBuilder t, int n);
public struct POINT { public int X; public int Y; }
"@
$pt = New-Object WV.U32+POINT
$pt.X = 1438; $pt.Y = 270
$hit = [WV.U32]::WindowFromPoint($pt)
$root = [WV.U32]::GetAncestor($hit, 2)
$sb = New-Object System.Text.StringBuilder 256
[void][WV.U32]::GetWindowText($root, $sb, 256)
$ownerPid = 0
[void][WV.U32]::GetWindowThreadProcessId($root, [ref]$ownerPid)
$owner = Get-Process -Id $ownerPid -ErrorAction SilentlyContinue
Write-Host "hit=$hit root=$root pid=$ownerPid proc=$($owner.ProcessName) title=[$($sb.ToString())]"
$c = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
Write-Host "afd pid=$($c.Id) hwnd=$($c.MainWindowHandle)"

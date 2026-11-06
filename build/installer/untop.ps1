Add-Type -Namespace WT -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern bool SetWindowPos(IntPtr h, IntPtr a, int x, int y, int cx, int cy, uint f);
"@
$c = Get-Process afd-client -ErrorAction SilentlyContinue | Select-Object -First 1
if ($c) {
  $c.Refresh()
  [WT.U32]::SetWindowPos($c.MainWindowHandle, [IntPtr](-2), 0, 0, 0, 0, 0x0003) | Out-Null
  Write-Host "topmost released"
}

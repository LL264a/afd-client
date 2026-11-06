Add-Type -Namespace Dpi -Name U32 -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll")] public static extern uint GetDpiForWindow(IntPtr h);
"@
Add-Type -AssemblyName System.Windows.Forms
$c = Get-Process afd-client | Select-Object -First 1
$c.Refresh()
try { "dpi=" + [Dpi.U32]::GetDpiForWindow($c.MainWindowHandle) } catch { "dpi query failed: $($_.Exception.Message)" }
"screen h=" + [System.Windows.Forms.Screen]::PrimaryScreen.Bounds.Height + " w=" + [System.Windows.Forms.Screen]::PrimaryScreen.Bounds.Width

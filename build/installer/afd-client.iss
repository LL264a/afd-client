; afd-client.iss — AFD 客户端 Windows 安装包 (Inno Setup 6)
;
; 构建: build\installer\build-installer.ps1 一键出包 (wails build → ISCC)。
; 设计:
;   - 安装模式可选: 默认每用户 (%LOCALAPPDATA%\Programs\afd-client, 不需要
;     管理员权限); 安装时对话框可切换"为所有用户" (管理员, Program Files)
;     —— PrivilegesRequiredOverridesAllowed (v0.36.2)
;   - WebView2 运行时缺失检测 + 内置官方引导器静默安装 (v0.36.2): Win10
;     LTSC/干净系统装完即可用, 不再"装完起不来"
;   - 客户端正在运行 (托盘下载中) 时: 检测命名互斥量, 提示先退出再装,
;     绝不静默杀进程打断下载
;   - 可选任务: 桌面快捷方式 (默认勾选) / 开机自启 (默认不勾)
;   - afd:// URL 协议注册 (v0.36.4, HKCU 每用户; 与运行时自注册/手动 .reg
;     同键幂等互覆盖; 卸载 uninsdeletekey 自动清除)
;   - 卸载只删程序本体; 配置/任务清单/已下载文件在 %USERPROFILE%, 不动

#define MyAppName "AFD 客户端"
#define MyAppExeName "afd-client.exe"

#ifndef AppVersion
#define AppVersion "0.0.0"
#endif

[Setup]
AppId={{24FA633A-DEFD-4F48-9826-B391B09E4DDA}}
AppName={#MyAppName}
AppVersion={#AppVersion}
AppPublisher=AFD
DefaultDirName={code:DefaultDir}
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog commandline
DisableProgramGroupPage=yes
OutputDir=output
OutputBaseFilename=AFD-Client-Setup-v{#AppVersion}
SetupIconFile=..\windows\icon.ico
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
; v0.37.0: 安装器跑 64 位模式 —— 默认 32 位安装器写 HKCU\Software\Classes
; 会被 WOW64 重定向到 32 位视图, 而 64 位浏览器 (Chrome/Edge) 读的是 64 位
; 视图 → 协议唤起"装了却没生效"; 同理卸载时 uninsdeletekey 也清不到真身
; (留下指向已卸载 exe 的僵尸协议项)。x64compatible = x64 + ARM64 上的
; x64 模拟 (客户端是 amd64)。
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
UninstallDisplayIcon={app}\{#MyAppExeName}
; 运行中检测: 与 singleinstance_windows.go 的 CreateMutexW 同名
AppMutex=Local\AFD-Client-v1

[Languages]
Name: "chinese"; MessagesFile: "ChineseSimplified.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"
Name: "autostart"; Description: "开机自动启动 (托盘常驻, 后台下载)"; GroupDescription: "附加任务:"; Flags: unchecked

[Files]
Source: "..\bin\{#MyAppExeName}"; DestDir: "{app}"; Flags: ignoreversion
; WebView2 Evergreen 引导器 (官方签名 ~1.9MB, 在线安装运行时)
Source: "MicrosoftEdgeWebview2Setup.exe"; DestDir: "{tmp}"; Flags: ignoreversion

[Icons]
Name: "{autoprograms}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"
Name: "{autodesktop}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; Tasks: desktopicon
Name: "{userstartup}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; Tasks: autostart

[Run]
Filename: "{app}\{#MyAppExeName}"; Description: "立即运行 {#MyAppName}"; Flags: nowait postinstall skipifsilent

[UninstallRun]
; 兜底: 卸载前确保进程退出 (正常路径是 AppMutex 提示用户手动退出)
Filename: "{cmd}"; Parameters: "/C taskkill /IM {#MyAppExeName} /F 2>nul & exit 0"; Flags: runhidden; RunOnceId: "KillApp"

[Registry]
; afd:// URL 协议 (v0.36.4): 浏览器/其它程序点击 afd://download?... 唤起客户端
; 的下载请求, 整条 URL 作为带引号的单参数传给 exe。每用户 HKCU (无需管理员,
; 两种安装模式都适用); uninsdeletekey 写在根键上, 卸载时整树自动清除。
; 客户端运行时每次启动也会幂等重写同一批键 (afdproto_windows.go), 便携版
; 双击运行后同样生效 —— 三处写入值一致, 无冲突。
Root: HKCU; Subkey: "Software\Classes\afd"; ValueType: string; ValueName: ""; ValueData: "URL:AFD 下载协议"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Classes\afd"; ValueType: string; ValueName: "URL Protocol"; ValueData: ""
Root: HKCU; Subkey: "Software\Classes\afd\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\{#MyAppExeName}"" ""%1"""

[Code]
const
  WebView2Guid = '{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}';
  WebView2SetupExe = 'MicrosoftEdgeWebview2Setup.exe';

// DefaultDir: 按安装模式给默认目录 (管理员=Program Files, 用户=LOCALAPPDATA)
function DefaultDir(Param: string): string;
begin
  if IsAdminLoggedOn() then
    Result := ExpandConstant('{autopf}\afd-client')
  else
    Result := ExpandConstant('{localappdata}\Programs\afd-client');
end;

// WebView2Installed: 检测 Evergreen 运行时 (pv 非空且非 0.0.0.0 即已装;
// 三个注册表视图全查 —— HKLM 64/32 + HKCU, 见 MS 官方判定文档)
function WebView2Installed(): Boolean;
var
  pv: string;
begin
  Result := False;
  if RegQueryStringValue(HKLM, 'SOFTWARE\Microsoft\EdgeUpdate\Clients\' + WebView2Guid, 'pv', pv) or
     RegQueryStringValue(HKLM, 'SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\' + WebView2Guid, 'pv', pv) or
     RegQueryStringValue(HKCU, 'SOFTWARE\Microsoft\EdgeUpdate\Clients\' + WebView2Guid, 'pv', pv) then
    Result := (pv <> '') and (pv <> '0.0.0.0');
end;

// CurStepChanged(ssPostInstall): 装完客户端后检测 WebView2 —— 缺失则用
// 内置官方引导器静默安装。管理员上下文直接 Exec; 每用户安装走 'runas'
// 弹 UAC (WebView2 运行时只支持每机安装), 用户拒绝 UAC → 给手动安装指引。
procedure CurStepChanged(CurStep: TSetupStep);
var
  rc: Integer;
  ok: Boolean;
begin
  if CurStep <> ssPostInstall then Exit;
  if WebView2Installed() then Exit;
  if MsgBox('系统缺少 WebView2 运行时 (客户端界面依赖它, 约 2MB)。现在自动安装吗? (可能弹出管理员授权)',
            mbConfirmation, MB_YESNO) = IDNO then
    Exit;
  ok := False;
  if IsAdminLoggedOn() then
  begin
    if Exec(ExpandConstant('{tmp}\') + WebView2SetupExe, '/silent /install', '', SW_SHOW, ewWaitUntilTerminated, rc) then
      ok := (rc = 0) and WebView2Installed();
  end
  else
  begin
    if ShellExec('runas', ExpandConstant('{tmp}\') + WebView2SetupExe, '/silent /install', '', SW_SHOW, ewWaitUntilTerminated, rc) then
      ok := WebView2Installed();
  end;
  if not ok then
    MsgBox('WebView2 运行时未能自动安装, 客户端启动需要它。请手动安装: https://developer.microsoft.com/microsoft-edge/webview2/',
           mbError, MB_OK);
end;

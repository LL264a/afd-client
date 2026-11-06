; afd-client.iss — AFD 客户端 Windows 安装包 (Inno Setup 6)
;
; 构建: build\installer\build-installer.ps1 一键出包 (wails build → ISCC)。
; 设计:
;   - 每用户安装 (%LOCALAPPDATA%\Programs\afd-client), 不需要管理员权限
;   - 客户端正在运行 (托盘下载中) 时: 检测命名互斥量, 提示先退出再装,
;     绝不静默杀进程打断下载
;   - 可选任务: 桌面快捷方式 (默认勾选) / 开机自启 (默认不勾)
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
DefaultDirName={localappdata}\Programs\afd-client
PrivilegesRequired=lowest
DisableProgramGroupPage=yes
OutputDir=output
OutputBaseFilename=AFD-Client-Setup-v{#AppVersion}
SetupIconFile=..\windows\icon.ico
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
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

[Icons]
Name: "{autoprograms}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"
Name: "{autodesktop}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; Tasks: desktopicon
Name: "{userstartup}\{#MyAppName}"; Filename: "{app}\{#MyAppExeName}"; Tasks: autostart

[Run]
Filename: "{app}\{#MyAppExeName}"; Description: "立即运行 {#MyAppName}"; Flags: nowait postinstall skipifsilent

[UninstallRun]
; 兜底: 卸载前确保进程退出 (正常路径是 AppMutex 提示用户手动退出)
Filename: "{cmd}"; Parameters: "/C taskkill /IM {#MyAppExeName} /F 2>nul & exit 0"; Flags: runhidden; RunOnceId: "KillApp"

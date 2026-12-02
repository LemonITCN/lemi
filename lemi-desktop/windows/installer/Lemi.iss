; Lemi Windows 安装程序（Inno Setup 6.3 或更新）。
; 按用户安装、不需要管理员（装到 %LOCALAPPDATA%\Programs\Lemi），开始菜单快捷方式、可选桌面快捷方式，
; 在「打开方式」里登记 .sqlite / .sqlite3 / .db / .db3 / .sql（不抢默认程序，docs/desktop.md §5.3）；
; 卸载时询问是否一并删除数据目录 %LOCALAPPDATA%\LemiDesktop（默认不删）。
;
; 由 lemi-desktop/scripts/build-windows.sh --installer 调用：
;   ISCC /DAppVersion=0.3.0-beta.1 /DAppVersionNum=0.3.0 /DArch=x64|arm64 /DSourceDir=<组装好的程序目录> /DOutputDir=<输出目录> Lemi.iss
; 客户端在线升级时静默运行：Lemi-<版本>-windows-<架构>-setup.exe /VERYSILENT /SUPPRESSMSGBOXES /NORESTART /CLOSEAPPLICATIONS

#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif
#ifndef AppVersionNum
  #define AppVersionNum AppVersion
#endif
#ifndef Arch
  #define Arch "x64"
#endif
#ifndef SourceDir
  #define SourceDir "..\dist\Lemi-" + AppVersion + "-windows-" + Arch
#endif
#ifndef OutputDir
  #define OutputDir "..\dist"
#endif
#if Arch != "x64" && Arch != "arm64"
  #error Arch 只能是 x64 或 arm64
#endif
#define HasChinese FileExists(AddBackslash(CompilerPath) + "Languages\ChineseSimplified.isl")
#define HasIcon FileExists(AddBackslash(SourcePath) + "..\Lemi\Resources\Lemi.ico")

[Setup]
AppId={{6F1D2C59-8B3E-4E1A-9C57-2B8D4A1E7C30}
AppName=Lemi
AppVersion={#AppVersion}
AppVerName=Lemi {#AppVersion}
AppPublisher=LemonIT.CN
AppPublisherURL=https://github.com/LemonITCN/lemi
AppSupportURL=https://github.com/LemonITCN/lemi/issues
AppUpdatesURL=https://github.com/LemonITCN/lemi/releases
AppCopyright=Copyright (C) 2026 LemonIT.CN
VersionInfoVersion={#AppVersionNum}
VersionInfoProductVersion={#AppVersionNum}
VersionInfoDescription=Lemi Setup
; 按用户安装：不需要管理员，{autopf} 即 %LOCALAPPDATA%\Programs
PrivilegesRequired=lowest
DefaultDirName={autopf}\Lemi
DefaultGroupName=Lemi
DisableProgramGroupPage=yes
DisableDirPage=auto
DisableReadyPage=yes
UsePreviousAppDir=yes
#if Arch == "arm64"
ArchitecturesAllowed=arm64
ArchitecturesInstallIn64BitMode=arm64
#else
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
#endif
; Windows 10 1809 起（界面清单里声明的最低版本）
MinVersion=10.0.17763
OutputDir={#OutputDir}
OutputBaseFilename=Lemi-{#AppVersion}-windows-{#Arch}-setup
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
ShowLanguageDialog=auto
UninstallDisplayName=Lemi
UninstallDisplayIcon={app}\Lemi.exe
; 升级时用重启管理器关掉正在运行的 Lemi 与核心（静默升级配合 /CLOSEAPPLICATIONS）
CloseApplications=yes
RestartApplications=no
ChangesAssociations=yes
#if HasIcon
SetupIconFile=..\Lemi\Resources\Lemi.ico
#endif

[Languages]
Name: "en"; MessagesFile: "compiler:Default.isl"
#if HasChinese
Name: "zh"; MessagesFile: "compiler:Languages\ChineseSimplified.isl"
#endif

[CustomMessages]
en.DeleteData=Also delete Lemi data on this computer?%n%n%1%n%nIt holds the local connections, saved queries, sign-in sessions and the local database of Lemi. This cannot be undone.
en.StillRunning=Lemi is still running. Quit Lemi (including from the notification area) and try again.
#if HasChinese
zh.DeleteData=同时删除这台电脑上的 Lemi 数据吗？%n%n%1%n%n里面有本机的连接、收藏的查询、登录状态与本机内核的数据库，删除后无法恢复。
zh.StillRunning=Lemi 还在运行。请先退出 Lemi（包括通知区域里的图标），再重试。
#endif

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked

[Files]
Source: "{#SourceDir}\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{autoprograms}\Lemi"; Filename: "{app}\Lemi.exe"; WorkingDir: "{app}"
Name: "{autodesktop}\Lemi"; Filename: "{app}\Lemi.exe"; WorkingDir: "{app}"; Tasks: desktopicon

[Registry]
; 「打开方式」：只加到 OpenWithProgids，不改默认程序。PrivilegesRequired=lowest 时 HKA 即 HKCU\Software\Classes
Root: HKA; Subkey: "Software\Classes\Lemi.File"; ValueType: string; ValueName: ""; ValueData: "Lemi"; Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\Lemi.File\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\Lemi.exe,0"
Root: HKA; Subkey: "Software\Classes\Lemi.File\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\Lemi.exe"" ""%1"""
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe"; ValueType: string; ValueName: "FriendlyAppName"; ValueData: "Lemi"; Flags: uninsdeletekey
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\Lemi.exe"" ""%1"""
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe\SupportedTypes"; ValueType: string; ValueName: ".sqlite"; ValueData: ""
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe\SupportedTypes"; ValueType: string; ValueName: ".sqlite3"; ValueData: ""
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe\SupportedTypes"; ValueType: string; ValueName: ".db"; ValueData: ""
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe\SupportedTypes"; ValueType: string; ValueName: ".db3"; ValueData: ""
Root: HKA; Subkey: "Software\Classes\Applications\Lemi.exe\SupportedTypes"; ValueType: string; ValueName: ".sql"; ValueData: ""
Root: HKA; Subkey: "Software\Classes\.sqlite\OpenWithProgids"; ValueType: string; ValueName: "Lemi.File"; ValueData: ""; Flags: uninsdeletevalue
Root: HKA; Subkey: "Software\Classes\.sqlite3\OpenWithProgids"; ValueType: string; ValueName: "Lemi.File"; ValueData: ""; Flags: uninsdeletevalue
Root: HKA; Subkey: "Software\Classes\.db\OpenWithProgids"; ValueType: string; ValueName: "Lemi.File"; ValueData: ""; Flags: uninsdeletevalue
Root: HKA; Subkey: "Software\Classes\.db3\OpenWithProgids"; ValueType: string; ValueName: "Lemi.File"; ValueData: ""; Flags: uninsdeletevalue
Root: HKA; Subkey: "Software\Classes\.sql\OpenWithProgids"; ValueType: string; ValueName: "Lemi.File"; ValueData: ""; Flags: uninsdeletevalue

[Run]
Filename: "{app}\Lemi.exe"; Description: "{cm:LaunchProgram,Lemi}"; Flags: nowait postinstall skipifsilent

[Code]
// 界面运行期间一直持有这个互斥量（AppHost.Run）；卸载前检查，避免删不掉正在运行的程序
function InitializeUninstall(): Boolean;
begin
  Result := True;
  if CheckForMutexes('LemiDesktopApp') then
  begin
    if not UninstallSilent then
      MsgBox(CustomMessage('StillRunning'), mbError, MB_OK);
    Result := False;
  end;
end;

// 数据目录（连接、收藏、登录状态、本机内核的数据库）默认保留；询问后才删，默认按钮是「否」
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  DataDir: String;
begin
  if CurUninstallStep <> usPostUninstall then
    Exit;
  DataDir := ExpandConstant('{localappdata}\LemiDesktop');
  if (not UninstallSilent) and DirExists(DataDir) then
    if MsgBox(FmtMessage(CustomMessage('DeleteData'), [DataDir]), mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES then
      DelTree(DataDir, True, True, True);
end;

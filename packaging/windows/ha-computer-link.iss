; ISCC /DAppVersion=<version> ha-computer-link.iss
; Packs build\ha-computer-link, the finished directory with both programs, into build\ha-computer-link-<version>-setup.exe.

; RedirectionGuard came with this version.
#if Ver < EncodeVer(6, 7, 0)
  #error Inno Setup 6.7 or newer is needed
#endif

#define AppName "HA Computer Link"
#define AppId "io.github.mmacierzanka.ha-computer-link"
#define Service "ha-computer-linkd"
#define Tray "ha-computer-link-tray.exe"
#define ActivatorId "{3C18C890-24E6-41D3-825E-97F006AB2619}"

[Setup]
AppId={#AppId}
AppName={#AppName}
AppVersion={#AppVersion}
AppPublisher=Marcin Macierzanka
AppPublisherURL=https://github.com/mmacierzanka/ha-computer-link
UninstallDisplayName={#AppName}
UninstallDisplayIcon={app}\{#Tray}
SetupIconFile=..\..\ui\qt\data\{#AppId}.ico
WizardStyle=modern
OutputDir=..\..\build
OutputBaseFilename=ha-computer-link-{#AppVersion}-setup
SolidCompression=yes
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
MinVersion=10.0.19045
PrivilegesRequired=admin
; Setup and Uninstall follow no links made by ordinary users, who may create directories in {commonappdata}.
RedirectionGuard=yes
; Always the language of Windows, English if there is no other.
ShowLanguageDialog=no
UsePreviousLanguage=no
; The service runs as LocalSystem from this directory, so it can't be chosen. PrepareToInstall refuses /DIR.
DefaultDirName={commonpf64}\{#AppName}
UsePreviousAppDir=no
DisableDirPage=yes
DisableProgramGroupPage=yes
; It would close only the programs of this session. PrepareToInstall ends those of all users.
CloseApplications=no

[Languages]
Name: "en"; MessagesFile: "compiler:Default.isl"
Name: "pl"; MessagesFile: "compiler:Languages\Polish.isl"

[CustomMessages]
OnlyDirectory=HA Computer Link can only be installed in %1.
UnknownDirectory=%1 already exists, but it doesn't belong to an installed HA Computer Link. Check what it contains, delete it and run Setup again.
ServiceStopFailed=The service of HA Computer Link didn't stop, so nothing was installed or removed. Restart Windows and try again.
ServiceSetupFailed=The service couldn't be set up, so no files were installed. If HA Computer Link was installed before, it stays installed.%n%nsc.exe %1%n%2
ServiceStartFailed=HA Computer Link is installed, but its service didn't start. The reason is in the Event Viewer, in the Application log, under the source {#Service}.
ServiceDeleteFailed=The service couldn't be removed, so nothing was uninstalled.%n%n%1
DeleteConfiguration=Delete the pairing with Home Assistant and the settings too?%n%nIf you keep them, HA Computer Link will be paired again as soon as you reinstall it.
pl.OnlyDirectory=HA Computer Link można zainstalować tylko w folderze %1.
pl.UnknownDirectory=Folder %1 już istnieje, ale nie należy do zainstalowanego programu HA Computer Link. Sprawdź jego zawartość, usuń go i uruchom instalator ponownie.
pl.ServiceStopFailed=Usługa HA Computer Link nie zatrzymała się, więc niczego nie zainstalowano ani nie usunięto. Uruchom ponownie system Windows i spróbuj jeszcze raz.
pl.ServiceSetupFailed=Nie udało się skonfigurować usługi, więc nie zainstalowano żadnych plików. Jeśli program HA Computer Link był już zainstalowany, pozostaje zainstalowany.%n%nsc.exe %1%n%2
pl.ServiceStartFailed=Program HA Computer Link jest zainstalowany, ale jego usługa się nie uruchomiła. Przyczynę znajdziesz w Podglądzie zdarzeń, w dzienniku Aplikacja, pod źródłem {#Service}.
pl.ServiceDeleteFailed=Nie udało się usunąć usługi, więc niczego nie odinstalowano.%n%n%1
pl.DeleteConfiguration=Usunąć też parowanie z Home Assistant i ustawienia?%n%nJeśli je zachowasz, HA Computer Link po ponownej instalacji od razu będzie sparowany.

[Files]
Source: "..\..\build\ha-computer-link\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs

[Icons]
Name: "{commonprograms}\{#AppName}"; Filename: "{app}\{#Tray}"

[Registry]
Root: HKLM; Subkey: "SYSTEM\CurrentControlSet\Services\EventLog\Application\{#Service}"; ValueType: expandsz; ValueName: "EventMessageFile"; ValueData: "%SystemRoot%\System32\EventCreate.exe"; Flags: uninsdeletekey
Root: HKLM; Subkey: "SYSTEM\CurrentControlSet\Services\EventLog\Application\{#Service}"; ValueType: dword; ValueName: "TypesSupported"; ValueData: "7"
Root: HKLM; Subkey: "Software\Classes\AppUserModelId\{#AppId}"; ValueType: expandsz; ValueName: "DisplayName"; ValueData: "{#AppName}"; Flags: uninsdeletekey
Root: HKLM; Subkey: "Software\Classes\AppUserModelId\{#AppId}"; ValueType: expandsz; ValueName: "IconUri"; ValueData: "{app}\{#AppId}.png"
Root: HKLM; Subkey: "Software\Classes\AppUserModelId\{#AppId}"; ValueType: string; ValueName: "CustomActivator"; ValueData: "{{#ActivatorId}"
Root: HKLM; Subkey: "Software\Classes\CLSID\{{#ActivatorId}"; Flags: uninsdeletekey
Root: HKLM; Subkey: "Software\Classes\CLSID\{{#ActivatorId}\LocalServer32"; ValueType: string; ValueData: """{app}\{#Tray}"""
Root: HKLM; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "{#AppName}"; ValueData: """{app}\{#Tray}"" --background"; Flags: uninsdeletevalue

[Run]
; Through Explorer, because runasoriginaluser alone has no effect when Setup was started as administrator.
Filename: "{win}\explorer.exe"; Parameters: """{app}\{#Tray}"""; Description: "{cm:LaunchProgram,{#AppName}}"; Flags: postinstall nowait skipifsilent runasoriginaluser

[Code]
const
  ServiceKey = 'SYSTEM\CurrentControlSet\Services\{#Service}';
  StartDisabled = 4;
  ERROR_SERVICE_CANNOT_ACCEPT_CTRL = 1061; { still starting or stopping }
  ERROR_SERVICE_DOES_NOT_EXIST = 1060;
  ERROR_SERVICE_NOT_ACTIVE = 1062;

var
  ServiceCreated, ServiceStopped, Installed, StartFailed: Boolean;

{ Returns the exit code, for sc.exe an error code of Windows. }
function RunTool(const Name, Params: String): Integer;
begin
  Exec(ExpandConstant('{sys}\') + Name, Params, '', SW_HIDE, ewWaitUntilTerminated, Result);
  Log(Format('%s %s: %d', [Name, Params, Result]));
end;

procedure ConfigureService(const Params: String);
var
  Error: Integer;
begin
  Error := RunTool('sc.exe', Params);
  if Error <> 0 then
    RaiseException(FmtMessage(CustomMessage('ServiceSetupFailed'), [Params, SysErrorMessage(Error)]));
end;

function ServiceDisabled: Boolean;
var
  Start: Cardinal;
begin
  Result := RegQueryDWordValue(HKLM, ServiceKey, 'Start', Start) and (Start = StartDisabled);
end;

{ Stops the service and waits up to 30 seconds until it has ended. True also when it isn't installed or doesn't run. }
function StopService: Boolean;
var
  Attempt, Error: Integer;
begin
  for Attempt := 1 to 60 do begin
    Error := RunTool('sc.exe', 'stop {#Service}');
    Result := (Error = ERROR_SERVICE_NOT_ACTIVE) or (Error = ERROR_SERVICE_DOES_NOT_EXIST);
    if Result or ((Error <> 0) and (Error <> ERROR_SERVICE_CANNOT_ACCEPT_CTRL)) then
      exit;
    Sleep(500);
  end;
end;

procedure EndTray;
begin
  RunTool('taskkill.exe', '/F /IM {#Tray}');
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Directory, Verb: String;
begin
  Directory := ExpandConstant('{commonpf64}\{#AppName}');
  if CompareText(ExpandConstant('{app}'), Directory) <> 0 then begin
    Result := FmtMessage(CustomMessage('OnlyDirectory'), [Directory]);
    exit;
  end;
  { Its permissions and what lies in it can't be trusted. A new one gets the permissions of Program Files. }
  if FileOrDirExists(Directory) and
     not RegKeyExists(HKLM, 'Software\Microsoft\Windows\CurrentVersion\Uninstall\{#AppId}_is1') then begin
    Result := FmtMessage(CustomMessage('UnknownDirectory'), [Directory]);
    exit;
  end;

  ServiceStopped := StopService;
  if not ServiceStopped then begin
    Result := CustomMessage('ServiceStopFailed');
    exit;
  end;
  EndTray;
  if RegKeyExists(HKLM, ServiceKey) then
    Verb := 'config {#Service}'
  else begin
    ServiceCreated := True;
    { It becomes automatic last, so that Windows never starts it with all privileges. }
    Verb := 'create {#Service} start= demand';
  end;
  try
    ConfigureService(Verb + ' type= own obj= LocalSystem DisplayName= "{#AppName}" binPath= "\"' +
      Directory + '\{#Service}.exe\""');
    ConfigureService('privs {#Service} SeTcbPrivilege/SeAssignPrimaryTokenPrivilege/SeIncreaseQuotaPrivilege/SeShutdownPrivilege/SeImpersonatePrivilege/SeSystemEnvironmentPrivilege');
    ConfigureService('failure {#Service} reset= 86400 actions= restart/5000/restart/5000/restart/60000');
    ConfigureService('failureflag {#Service} 1');
    if not ServiceDisabled then
      ConfigureService('config {#Service} start= auto');
  except
    Result := GetExceptionMessage;
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep <> ssPostInstall then
    exit;
  Installed := True;
  if ServiceDisabled then
    exit;
  StartFailed := RunTool('net.exe', 'start {#Service}') <> 0;
  if StartFailed then
    SuppressibleMsgBox(CustomMessage('ServiceStartFailed'), mbError, MB_OK, IDOK);
end;

function GetCustomSetupExitCode: Integer;
begin
  if StartFailed then
    Result := 100;
end;

{ After a failure or a cancelled installation: removes a new service, and one that would run with all privileges.
  Any other one is still the service of the installed version. }
procedure DeinitializeSetup;
begin
  if not ServiceStopped or Installed then
    exit;
  if ServiceCreated or not RegValueExists(HKLM, ServiceKey, 'RequiredPrivileges') then
    RunTool('sc.exe', 'delete {#Service}')
  else if not ServiceDisabled then
    RunTool('net.exe', 'start {#Service}');
end;

{ Nothing has been removed yet, and Uninstall ends with the code 1. }
procedure AbortUninstall(const Message: String);
begin
  SuppressibleMsgBox(Message, mbError, MB_OK, IDOK);
  Abort;
end;

function IsLink(const Path: String): Boolean;
var
  Found: TFindRec;
begin
  Result := FindFirst(Path, Found);
  if Result then begin
    Result := Found.Attributes and FILE_ATTRIBUTE_REPARSE_POINT <> 0;
    FindClose(Found);
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Error: Integer;
  Configuration: String;
begin
  if CurUninstallStep = usUninstall then begin
    if not StopService then
      AbortUninstall(CustomMessage('ServiceStopFailed'));
    EndTray;
    if RegKeyExists(HKLM, ServiceKey) then begin
      Error := RunTool('sc.exe', 'delete {#Service}');
      if Error <> 0 then
        AbortUninstall(FmtMessage(CustomMessage('ServiceDeleteFailed'), [SysErrorMessage(Error)]));
    end;
  end else if CurUninstallStep = usPostUninstall then begin
    Configuration := ExpandConstant('{commonappdata}\ha-computer-link');
    if not UninstallSilent and not IsLink(Configuration) and FileExists(Configuration + '\config.json') and
       (MsgBox(CustomMessage('DeleteConfiguration'), mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES) then begin
      DeleteFile(Configuration + '\config.json');
      DeleteFile(Configuration + '\config.json.tmp');
      DeleteFile(Configuration + '\settings.json');
      DeleteFile(Configuration + '\settings.json.tmp');
      DeleteFile(Configuration + '\systems.json');
      DeleteFile(Configuration + '\systems.json.tmp');
      RemoveDir(Configuration);
    end;
  end;
end;

; ISCC /DAppVersion=<version> ha-computer-link.iss
; Packs build\ha-computer-link, the finished directory with both programs, into build\ha-computer-link-<version>-setup.exe.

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
SetupIconFile=..\..\gui\data\{#AppId}.ico
WizardStyle=modern
OutputDir=..\..\build
OutputBaseFilename=ha-computer-link-{#AppVersion}-setup
SolidCompression=yes
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
MinVersion=10.0.19045
PrivilegesRequired=admin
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
en.OnlyDirectory=HA Computer Link can only be installed in %1.
pl.OnlyDirectory=HA Computer Link można zainstalować tylko w katalogu %1.
en.UnknownDirectory=%1 already exists, but it doesn't belong to an installed HA Computer Link. Check what it contains, delete it and run Setup again.
pl.UnknownDirectory=%1 już istnieje, ale nie należy do zainstalowanego HA Computer Link. Sprawdź jego zawartość, usuń go i uruchom instalator ponownie.
en.ServiceSetupFailed=The service couldn't be set up, so it was removed and no files were installed.%n%nsc.exe %1%n%2
pl.ServiceSetupFailed=Nie udało się skonfigurować usługi, więc została usunięta, a pliki nie zostały zainstalowane.%n%nsc.exe %1%n%2
en.ServiceStartFailed=HA Computer Link is installed, but its service didn't start. The reason is in the Event Viewer, in the Application log, under the source {#Service}.
pl.ServiceStartFailed=HA Computer Link jest zainstalowany, ale jego usługa się nie uruchomiła. Przyczynę znajdziesz w Podglądzie zdarzeń, w dzienniku Aplikacja, pod źródłem {#Service}.
en.ServiceDeleteFailed=The service couldn't be removed, so nothing was uninstalled.%n%n%1
pl.ServiceDeleteFailed=Nie udało się usunąć usługi, więc nic nie zostało odinstalowane.%n%n%1
en.DeleteConfiguration=Delete the pairing with Home Assistant and the settings too?%n%nIf you keep them, HA Computer Link will be paired again as soon as you reinstall it.
pl.DeleteConfiguration=Czy usunąć też parowanie z Home Assistant i ustawienia?%n%nJeśli je zachowasz, po ponownej instalacji HA Computer Link będzie od razu sparowany.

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

var
  ServiceCreated, ServiceReady, Installed, StartFailed: Boolean;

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

{ If the service doesn't stop, its program can't be replaced or deleted, and that is reported. }
procedure EndPrograms;
begin
  RunTool('taskkill.exe', '/F /IM {#Tray}');
  RunTool('net.exe', 'stop {#Service}');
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

  EndPrograms;
  ServiceCreated := not RegKeyExists(HKLM, ServiceKey);
  if ServiceCreated then
    Verb := 'create'
  else
    Verb := 'config';
  try
    { It becomes automatic last, so that Windows never starts it with all privileges. }
    if not ServiceDisabled then
      Verb := Verb + ' {#Service} start= demand'
    else
      Verb := Verb + ' {#Service}';
    ConfigureService(Verb + ' type= own obj= LocalSystem DisplayName= "{#AppName}" binPath= "\"' +
      Directory + '\{#Service}.exe\""');
    ConfigureService('privs {#Service} SeTcbPrivilege/SeAssignPrimaryTokenPrivilege/SeIncreaseQuotaPrivilege/SeShutdownPrivilege/SeImpersonatePrivilege');
    ConfigureService('failure {#Service} reset= 86400 actions= restart/5000/restart/5000/restart/60000');
    ConfigureService('failureflag {#Service} 1');
    if not ServiceDisabled then
      ConfigureService('config {#Service} start= auto');
    ServiceReady := True;
  except
    Result := GetExceptionMessage;
    RunTool('sc.exe', 'delete {#Service}');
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

{ When copying the files has failed or was cancelled. }
procedure DeinitializeSetup;
begin
  if not ServiceReady or Installed then
    exit;
  if ServiceCreated then
    RunTool('sc.exe', 'delete {#Service}')
  else if not ServiceDisabled then
    RunTool('net.exe', 'start {#Service}');
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Error: Integer;
  Configuration: String;
begin
  if CurUninstallStep = usUninstall then begin
    EndPrograms;
    if RegKeyExists(HKLM, ServiceKey) then begin
      Error := RunTool('sc.exe', 'delete {#Service}');
      if Error <> 0 then
        RaiseException(FmtMessage(CustomMessage('ServiceDeleteFailed'), [SysErrorMessage(Error)]));
    end;
  end else if CurUninstallStep = usPostUninstall then begin
    Configuration := ExpandConstant('{commonappdata}\ha-computer-link');
    if not UninstallSilent and FileExists(Configuration + '\config.json') and
       (MsgBox(CustomMessage('DeleteConfiguration'), mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES) then begin
      DeleteFile(Configuration + '\config.json');
      DeleteFile(Configuration + '\config.json.tmp');
      RemoveDir(Configuration);
    end;
  end;
end;

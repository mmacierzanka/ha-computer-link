# Installs, updates and uninstalls the program. Nothing pairs the service, so it gets no command that shuts down or locks
# the runner.
param([Parameter(Mandatory)][string]$Setup, [Parameter(Mandatory)][string]$Version)

$ErrorActionPreference = 'Stop'
if ($env:GITHUB_ACTIONS -ne 'true') { throw 'Only for a runner that is thrown away' }

$service = 'ha-computer-linkd'
$appId = 'io.github.mmacierzanka.ha-computer-link'
$activator = '{3C18C890-24E6-41D3-825E-97F006AB2619}'
$directory = "$env:ProgramFiles\HA Computer Link"
$tray = "$directory\ha-computer-link-tray.exe"
$configuration = "$env:ProgramData\ha-computer-link\config.json"
$settings = "$env:ProgramData\ha-computer-link\settings.json"
$systems = "$env:ProgramData\ha-computer-link\systems.json"
$log = "$env:RUNNER_TEMP\installer.log"
$serviceKey = "HKLM:\SYSTEM\CurrentControlSet\Services\$service"
$eventKey = "HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\$service"
$notificationKey = "HKLM:\Software\Classes\AppUserModelId\$appId"
$activatorKey = "HKLM:\Software\Classes\CLSID\$activator"
$runKey = 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Run'
$uninstallKey = "HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\${appId}_is1"
$shortcut = "$env:ProgramData\Microsoft\Windows\Start Menu\Programs\HA Computer Link.lnk"

function assert($condition, $message) { if (-not $condition) { throw $message } }
function same($actual, $expected, $what) { assert ("$actual" -ceq "$expected") "$what is '$actual' instead of '$expected'" }

function run-setup([string]$program, [int]$expected, [string]$arguments = '') {
  $process = Start-Process $program "/VERYSILENT /SUPPRESSMSGBOXES /NORESTART /LOG=`"$log`" $arguments" -PassThru
  $null = $process.Handle # without it the exit code gets lost
  if (-not $process.WaitForExit(120000)) { $process.Kill(); Get-Content $log; throw "$program doesn't end" }
  if ($process.ExitCode -ne $expected) { Get-Content $log; throw "$program ended with $($process.ExitCode) instead of $expected" }
}

function service-pid { (Get-CimInstance Win32_Service -Filter "Name='$service'").ProcessId }

# Takes a right to the service away from everyone while the block runs.
function without-right([string]$right, [scriptblock]$block) {
  $access = "$(sc.exe sdshow $service)".Trim()
  sc.exe sdset $service $access.Replace('D:', "D:(D;;$right;;;WD)")
  assert (-not $LASTEXITCODE) 'The access to the service was not changed'
  & $block
  if (Test-Path $serviceKey) { sc.exe sdset $service $access }
}

function check-status {
  $pipe = [IO.Pipes.NamedPipeClientStream]::new('.', 'ProtectedPrefix\Administrators\ha-computer-link', 'InOut', 'None', 'Identification')
  $pipe.Connect(5000)
  same $pipe.GetAccessControl().GetOwner([Security.Principal.SecurityIdentifier]) 'S-1-5-18' 'The owner of the pipe'
  $request = [Text.Encoding]::ASCII.GetBytes("GET /v1/status HTTP/1.1`r`nHost: localhost`r`nConnection: close`r`n`r`n")
  $pipe.Write($request, 0, $request.Length)
  $answer = [IO.StreamReader]::new($pipe).ReadToEnd()
  assert ($answer.StartsWith('HTTP/1.1 200 OK') -and $answer.Contains('"state":"not_paired"')) $answer
}

# The service has read the UEFI variables, unless the runner has none.
function check-privilege {
  $events = @((Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = $service }).Message)
  $failures = @($events -like "restarting into another system isn't available*") + @($events -like "the UEFI variables can't be used*")
  $failures | Select-Object -Unique | Out-Host
  assert (-not ($failures -notlike "*wasn't started with UEFI*")) 'The service has no access to the UEFI variables'
}

function check-files {
  foreach ($file in Get-ChildItem -Recurse -File build\ha-computer-link) {
    $installed = $file.FullName.Replace("$PWD\build\ha-computer-link", $directory)
    assert (Test-Path -LiteralPath $installed) "$installed is missing"
  }
  same (& "$directory\ha-computer-linkd.exe" --version) "ha-computer-linkd $Version" 'The version of the service'

  $administrators = 'S-1-5-18', 'S-1-5-32-544', 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464' # TrustedInstaller
  # Reading and running, also as the generic rights that directories pass on.
  $harmless = 0x1200A9 -bor 0xA0000000
  $sid = [Security.Principal.SecurityIdentifier]
  foreach ($path in @(Get-Item $directory) + @(Get-ChildItem -Recurse $directory)) {
    $acl = Get-Acl -LiteralPath $path.FullName
    assert ($acl.GetOwner($sid).Value -in $administrators) "$($path.FullName) belongs to $($acl.Owner)"
    $readable = $false
    foreach ($rule in $acl.GetAccessRules($true, $true, $sid)) {
      $who = $rule.IdentityReference.Value
      # CREATOR OWNER only stands for the owner of what is created inside, who is an administrator.
      if ($who -in $administrators -or ($who -eq 'S-1-3-0' -and $rule.PropagationFlags -band 2)) { continue }
      $rights = $rule.FileSystemRights.value__
      assert (-not ($rights -band -bnot $harmless)) "$who has $rights on $($path.FullName)"
      if ($who -eq 'S-1-5-32-545' -and ($rights -band 0x1200A9) -eq 0x1200A9) { $readable = $true }
    }
    assert $readable "Users can't read and run $($path.FullName)"
  }
}

function check-registration([int]$start) {
  $key = Get-ItemProperty $serviceKey
  same $key.ImagePath "`"$directory\ha-computer-linkd.exe`"" 'The command line of the service'
  same $key.ObjectName 'LocalSystem' 'The account'
  same $key.Type 16 'The type'
  same $key.Start $start 'The start'
  same ($key.RequiredPrivileges -join '/') 'SeTcbPrivilege/SeAssignPrimaryTokenPrivilege/SeIncreaseQuotaPrivilege/SeShutdownPrivilege/SeImpersonatePrivilege/SeSystemEnvironmentPrivilege' 'The list of privileges'
  same $key.FailureActionsOnNonCrashFailures 1 'The recovery after an error'
  same $key.PreshutdownTimeout '' 'The preshutdown timeout'
  $recovery = $key.FailureActions
  same (@(0, 12) + (20..40 | Where-Object { $_ % 4 -eq 0 }) | ForEach-Object { [BitConverter]::ToInt32($recovery, $_) }) `
    '86400 3 1 5000 1 5000 1 60000' 'The recovery'

  $key = Get-Item $eventKey
  same $key.GetValue('EventMessageFile', '', 'DoNotExpandEnvironmentNames') '%SystemRoot%\System32\EventCreate.exe' 'EventMessageFile'
  same $key.GetValueKind('EventMessageFile') 'ExpandString' 'The type of EventMessageFile'
  same $key.GetValue('TypesSupported') 7 'TypesSupported'
  same $key.GetValueKind('TypesSupported') 'DWord' 'The type of TypesSupported'

  $key = Get-Item $notificationKey
  same $key.GetValue('DisplayName') 'HA Computer Link' 'DisplayName'
  same $key.GetValueKind('DisplayName') 'ExpandString' 'The type of DisplayName'
  same $key.GetValue('IconUri') "$directory\$appId.png" 'IconUri'
  same $key.GetValueKind('IconUri') 'ExpandString' 'The type of IconUri'
  assert (Test-Path $key.GetValue('IconUri')) 'The icon of the notifications is missing'
  same $key.GetValue('CustomActivator') $activator 'CustomActivator'
  same $key.GetValueKind('CustomActivator') 'String' 'The type of CustomActivator'
  same (Get-Item "$activatorKey\LocalServer32").GetValue('') "`"$tray`"" 'LocalServer32'

  same (Get-Item $runKey).GetValue('HA Computer Link') "`"$tray`" --background" 'The start at login'
  same (New-Object -ComObject WScript.Shell).CreateShortcut($shortcut).TargetPath $tray 'The Start menu entry'
}

function check-removed {
  # Windows deletes the service, and the uninstaller itself, a moment after the first process has ended.
  for ($i = 0; ((Test-Path $directory) -or (Test-Path $serviceKey)) -and $i -lt 30; $i++) { Start-Sleep 1 }
  foreach ($path in $directory, $serviceKey, $eventKey, $notificationKey, $activatorKey, $uninstallKey, $shortcut) {
    assert (-not (Test-Path $path)) "$path is left"
  }
  assert ((Get-Item $runKey).GetValueNames() -notcontains 'HA Computer Link') 'The start at login is left'
  assert (-not (Get-Process ha-computer-link*)) 'A program still runs'
}

Write-Host '== Refused installations leave nothing'
run-setup $Setup 7 "/DIR=`"$env:PUBLIC\HA Computer Link`""
assert (-not (Test-Path "$env:PUBLIC\HA Computer Link")) 'Installed in another directory'
run-setup $Setup 7 "/LANG=pl /DIR=`"$env:PUBLIC\HA Computer Link`""
$polish = "mo$([char]0x17C)na zainstalowa$([char]0x107)" # PowerShell reads this file without a BOM as ANSI
assert (Select-String -SimpleMatch $polish $log) 'The Polish message is missing or garbled'
check-removed
New-Item $directory -ItemType Directory | Out-Null
run-setup $Setup 7
assert (-not (Get-ChildItem $directory)) 'Installed in a directory that was there before'
Remove-Item $directory
# Registered by hand, so with all privileges.
New-Service $service -BinaryPathName 'C:\none.exe' | Out-Null
without-right DC { run-setup $Setup 7 }
check-removed

Write-Host '== Install'
run-setup $Setup 0
check-files
check-registration 2
check-status
check-privilege

Write-Host '== Update'
Stop-Service $service
Set-Content $configuration, $settings, $systems '{}' -Encoding Ascii
# As a version before 0.6.0 registered it.
sc.exe privs $service SeTcbPrivilege/SeAssignPrimaryTokenPrivilege/SeIncreaseQuotaPrivilege/SeShutdownPrivilege/SeImpersonatePrivilege
assert (-not $LASTEXITCODE) 'The list of privileges was not changed'
Start-Service $service
$program = Start-Process $tray --background -PassThru
Start-Sleep 5
assert (-not $program.HasExited) 'The tray program ended, although the service runs'
$servicePid = service-pid
Remove-Item "$directory\licenses\README.txt"
run-setup $Setup 0
assert $program.HasExited 'The update left the tray program running'
assert ((service-pid) -ne $servicePid) 'The update left the service running'
check-files
check-registration 2
check-status
same (Get-Content -Raw $configuration).Trim() '{}' 'The configuration'

Write-Host '== A service that does not stop is left alone'
$servicePid = service-pid
without-right WP {
  run-setup $Setup 7
  run-setup "$directory\unins000.exe" 1
}
same (service-pid) $servicePid 'The process of the service'
check-files
check-registration 2
check-status

Write-Host '== The old service runs again after a failed copy'
$file = [IO.File]::Open("$directory\licenses\README.txt", 'Open', 'Read', 'Read')
run-setup $Setup 5
$file.Close()
assert ((service-pid) -ne $servicePid) 'The service was not stopped'
check-files
check-registration 2
check-status

Write-Host '== Update with the service disabled'
sc.exe config $service start= disabled
Stop-Service $service
without-right DC { run-setup $Setup 7 }
check-registration 4
run-setup $Setup 0
check-files
check-registration 4
same (Get-Service $service).Status 'Stopped' 'The disabled service'

Write-Host '== Uninstall'
sc.exe config $service start= auto
Start-Service $service
$program = Start-Process $tray --background -PassThru
Start-Sleep 5
assert (-not $program.HasExited) 'The tray program ended, although the service runs'
run-setup "$directory\unins000.exe" 0
check-removed
foreach ($file in $configuration, $settings, $systems) { same (Get-Content -Raw $file).Trim() '{}' $file }

Write-Host '== A service that does not start is reported'
icacls.exe $configuration /setowner '*S-1-5-32-545'
run-setup $Setup 100
check-registration 2
run-setup "$directory\unins000.exe" 0
check-removed
exit 0

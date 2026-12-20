#Requires -RunAsAdministrator
<#
.SYNOPSIS
  Run the claude-delegate viewer (`claude-delegate serve`) from a scheduled task, so it is up
  whether or not anyone is logged in.

.DESCRIPTION
  Registers (or updates) the task "Claude Delegate Viewer":
    - runs `claude-delegate serve` as you, LogonType Password (stored credential), so the
      process gets a full logon with your profile. S4U also works without a logon but gives
      the process no credentials or DPAPI keys; Password is the conservative choice.
    - triggers at boot (1 minute delay) and every 15 minutes. While the viewer runs the task
      stays Running and the repeats are ignored; if it exits, the next repeat restarts it.
  Then it removes a Startup-folder launcher (claude-delegate-serve.vbs) if there is one,
  stops any viewer already running, and starts the task.

  Run it in an elevated PowerShell. It asks for your Windows / Microsoft account password
  (not a PIN). Re-run it after changing that password, or the task will fail to start.

.PARAMETER Exe
  Path to claude-delegate.exe. Default: ~\.local\bin\claude-delegate.exe

.PARAMETER Addr
  Listen address passed to `serve`. Default: 127.0.0.1:7788
#>
param(
    [string]$Exe = (Join-Path $env:USERPROFILE '.local\bin\claude-delegate.exe'),
    [string]$Addr = '127.0.0.1:7788'
)

$ErrorActionPreference = 'Stop'
$taskName = 'Claude Delegate Viewer'
$startup  = Join-Path ([Environment]::GetFolderPath('Startup')) 'claude-delegate-serve.vbs'
$user     = "$env:COMPUTERNAME\$env:USERNAME"

if (-not (Test-Path $Exe)) { throw "$Exe not found (pass -Exe <path>)" }

$cred  = Get-Credential -UserName $user -Message "Password for $user (not a PIN)"
$plain = $cred.GetNetworkCredential().Password

$action = New-ScheduledTaskAction -Execute $Exe -Argument "serve --addr $Addr" -WorkingDirectory $env:USERPROFILE
$boot   = New-ScheduledTaskTrigger -AtStartup
$boot.Delay = 'PT1M'
$heal   = New-ScheduledTaskTrigger -Once -At (Get-Date).Date -RepetitionInterval (New-TimeSpan -Minutes 15)
$heal.Repetition.Duration = ''   # repeat indefinitely ([TimeSpan]::MaxValue is rejected)
$settings = New-ScheduledTaskSettingsSet -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable

Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $boot, $heal -Settings $settings `
    -User $user -Password $plain -RunLevel Limited `
    -Description "claude-delegate viewer on $Addr (github.com/MarimerLLC/claude-utils)" `
    -Force | Out-Null
Remove-Variable plain

if (Test-Path $startup) { Remove-Item $startup; "Removed $startup" }
Get-CimInstance Win32_Process -Filter "Name = 'claude-delegate.exe'" |
    Where-Object { $_.CommandLine -match '\bserve\b' } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force; "Stopped the viewer already running (pid $($_.ProcessId))" }
Start-Sleep 1

Start-ScheduledTask -TaskName $taskName
Start-Sleep 3
$t = Get-ScheduledTask -TaskName $taskName
"Task: $($t.State)  LogonType: $($t.Principal.LogonType)  User: $($t.Principal.UserId)"
try {
    $info = Invoke-RestMethod "http://$Addr/api/info" -TimeoutSec 5
    "Viewer up at http://$Addr/ (machine: $($info.machine))"
} catch {
    "Viewer NOT answering at http://$Addr/: $($_.Exception.Message)"
}

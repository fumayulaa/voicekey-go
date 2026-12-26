#Requires -RunAsAdministrator
param(
    [string]$ExePath = "$env:LOCALAPPDATA\VoiceKey\voicekey.exe",
    [string]$TaskName = "VoiceKeyElevated"
)

$ErrorActionPreference = "Stop"
if (-not (Test-Path $ExePath)) {
    throw "VoiceKey binary not found at $ExePath"
}

# Remove legacy HKCU\Run entry to prevent duplicate non-elevated instance
Remove-ItemProperty -Path "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run" -Name "VoiceKey" -ErrorAction SilentlyContinue

# Stop any existing non-elevated instance
Get-Process -Name "voicekey" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 300

$userId = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
if (-not $userId) { $userId = "$env:COMPUTERNAME\$env:USERNAME" }
$action = New-ScheduledTaskAction -Execute $ExePath -Argument "--tray-only" -WorkingDirectory (Split-Path $ExePath)
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $userId
$principal = New-ScheduledTaskPrincipal -UserId $userId -LogonType Interactive -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew

Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $TaskName
Write-Output "Registered and started elevated task '$TaskName' -> $ExePath (RunLevel=Highest, Interactive)"

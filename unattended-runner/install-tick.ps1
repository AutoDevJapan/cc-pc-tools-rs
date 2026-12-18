$ErrorActionPreference = 'Stop'
$taskName = 'CC-DiscordAskTick'
$runtime = 'D:\CC\Tools\discord-ask\unattended-runner.exe'
$launcher = 'D:\CC\Tools\discord-ask\discord-ask-tick-hidden.vbs'
$launcherSource = Join-Path $PSScriptRoot 'deployment/discord-ask-tick-hidden.vbs'
if (-not (Test-Path -LiteralPath $runtime -PathType Leaf)) { throw 'Runner executable is missing' }
if (-not (Test-Path -LiteralPath $launcherSource -PathType Leaf)) { throw 'Runner launcher source is missing' }
if (-not (Test-Path -LiteralPath $launcher -PathType Leaf)) { throw 'Installed runner launcher is missing or is not a file' }
$installed = Get-Item -LiteralPath $launcher
if ($installed.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Installed runner launcher is a link' }
$task = Get-ScheduledTask -TaskName $taskName
$expected = [regex]::Escape($launcher)
$argumentPattern = '^\s*(?://(?:B|Nologo)\s+)*(?:"' + $expected + '"|' + $expected + ')\s*$'
if ($task.Actions.Count -ne 1 -or [IO.Path]::GetFileName($task.Actions[0].Execute) -ine 'wscript.exe' -or
    $task.Actions[0].Arguments -notmatch $argumentPattern) { throw 'Original tick task differs' }
# Check support before replacing the launcher. Help never opens state.
$usage = @(& $runtime conversation-receiver-tick --help)
$usageExit = $LASTEXITCODE
if ($usageExit -ne 0 -or $usage -notcontains 'usage: unattended-runner conversation-receiver-tick [--drain-agent-results]') { throw 'Install the matching runner executable before the tick launcher' }
$changeId = [guid]::NewGuid().ToString('N')
$staged = "$launcher.$changeId.stage"
$previous = "$launcher.$changeId.previous"
[IO.File]::Copy($launcherSource, $staged)
[IO.File]::Replace($staged, $launcher, $previous)
[ordered]@{ task = $taskName; launcher = $launcher; previous_launcher = $previous } | ConvertTo-Json

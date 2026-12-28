@echo off
cd /d "%~dp0"
powershell.exe -NoProfile -Command "$p = (Read-Host 'Outgoing Bluetooth COM port (e.g. COM7)').Trim(); if ($p -notmatch '^COM[1-9][0-9]{0,4}$') { Write-Error 'Expected an outgoing COM port, e.g. COM7'; exit 1 }; if (Test-Path -LiteralPath '.\phonepilot-debug-robot.exe') { & '.\phonepilot-debug-robot.exe' -bt $p } else { go run . -bt $p }; exit $LASTEXITCODE"
pause

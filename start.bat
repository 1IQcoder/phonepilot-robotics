@echo off
cd /d "%~dp0"
if exist phonepilot-debug-robot.exe (
    phonepilot-debug-robot.exe
) else (
    go run .
)
pause

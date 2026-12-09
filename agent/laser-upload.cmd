@echo off
rem Laser Upload Agent: Doppelklick oeffnet das Menue.
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0laser-upload.ps1" %*
if errorlevel 1 pause

@echo off
rem Melder-Client entfernen (Autostart, Programmdatei).
rem Konfiguration und Log in %APPDATA%\Meldungen bleiben erhalten;
rem mit "uninstall.cmd /all" werden sie ebenfalls geloescht.
setlocal
set "DEST=%LOCALAPPDATA%\Programs\Melder"

if exist "%DEST%\melder.exe" (
  start "" /wait "%DEST%\melder.exe" --uninstall
) else (
  reg delete "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v Melder /f >nul 2>&1
)

taskkill /F /IM melder.exe /FI "USERNAME eq %USERNAME%" >nul 2>&1
timeout /t 1 /nobreak >nul
if exist "%DEST%" rmdir /S /Q "%DEST%"

if /I "%~1"=="/all" (
  if exist "%APPDATA%\Meldungen" rmdir /S /Q "%APPDATA%\Meldungen"
  echo Konfiguration und Log geloescht.
)
echo Melder wurde entfernt.
exit /b 0

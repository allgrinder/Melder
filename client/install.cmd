@echo off
rem Melder-Client installieren bzw. aktualisieren (ohne Adminrechte).
rem
rem   install.cmd                                    nur installieren/aktualisieren
rem   install.cmd 192.168.1.50 mld_...             zusaetzlich Server (IP oder Adresse) und Token eintragen
rem
rem Kopiert melder.exe nach %LOCALAPPDATA%\Programs\Melder, richtet den
rem Autostart ein und startet den Client.
setlocal
set "SRC=%~dp0melder.exe"
set "DEST=%LOCALAPPDATA%\Programs\Melder"

if not exist "%SRC%" (
  echo FEHLER: melder.exe nicht gefunden. Sie muss neben install.cmd liegen.
  exit /b 1
)

rem Laufende Instanz dieses Benutzers beenden (fuer Updates).
taskkill /F /IM melder.exe /FI "USERNAME eq %USERNAME%" >nul 2>&1
timeout /t 1 /nobreak >nul

if not exist "%DEST%" mkdir "%DEST%"
copy /Y "%SRC%" "%DEST%\melder.exe" >nul
if errorlevel 1 (
  echo FEHLER: Kopieren nach %DEST% fehlgeschlagen.
  exit /b 1
)

if not "%~2"=="" (
  start "" /wait "%DEST%\melder.exe" --server "%~1" --token "%~2"
)

start "" /wait "%DEST%\melder.exe" --install
if errorlevel 1 (
  echo FEHLER: Autostart konnte nicht eingerichtet werden.
  exit /b 1
)

start "" "%DEST%\melder.exe"
echo.
echo Melder ist installiert: %DEST%\melder.exe
echo Konfiguration: %APPDATA%\Meldungen\config.json
echo Das Symbol erscheint im Infobereich der Taskleiste (ggf. unter dem Pfeil).
exit /b 0

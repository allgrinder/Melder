@echo off
rem Baut den Client unter Windows (Go muss installiert sein).
rem Ergebnis: dist\melder.exe
setlocal
cd /d "%~dp0"
if not exist dist mkdir dist
set CGO_ENABLED=0
set GOOS=windows
if "%GOARCH%"=="" set GOARCH=amd64
go build -trimpath -ldflags "-s -w -H=windowsgui" -o dist\melder.exe .\cmd\melder
if errorlevel 1 exit /b 1
copy /Y install.cmd dist\ >nul
copy /Y uninstall.cmd dist\ >nul
echo dist\melder.exe erstellt.

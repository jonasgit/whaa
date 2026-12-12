@echo off
rem Builds hemaktie for Windows into dist\.
rem   make         build hemaktie-win32.exe (reads HEMAKTIE.MDB) and
rem                hemaktie-win64.exe / hemaktie-winarm64.exe (read HEMAKTIE.sqlite)
rem   make test    run the tests
rem   make clean   delete dist\
setlocal
set CGO_ENABLED=0

if "%~1"=="" goto build
if /i "%~1"=="build" goto build
if /i "%~1"=="test" goto test
if /i "%~1"=="clean" goto clean
echo usage: make [build^|test^|clean]
exit /b 2

:build
set GOOS=windows
set GOARCH=386
go build -trimpath -ldflags "-s -w" -o dist\hemaktie-win32.exe . || exit /b 1
set GOARCH=amd64
go build -trimpath -ldflags "-s -w" -o dist\hemaktie-win64.exe . || exit /b 1
set GOARCH=arm64
go build -trimpath -ldflags "-s -w" -o dist\hemaktie-winarm64.exe . || exit /b 1
echo built dist\hemaktie-win32.exe, dist\hemaktie-win64.exe, dist\hemaktie-winarm64.exe
exit /b 0

:test
go test ./... || exit /b 1
exit /b 0

:clean
if exist dist rmdir /s /q dist
exit /b 0

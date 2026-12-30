@echo off
setlocal DisableDelayedExpansion
chcp 65001 >nul
title Auto File Research
echo Auto File Research - запуск в WSL2
echo.
where wsl.exe >nul 2>nul || goto :linux
wsl.exe --cd ~ --exec bash -c "test $EUID -ne 0 && command -v git >/dev/null" || goto :linux
wsl.exe --cd ~ --exec bash -c "docker info >/dev/null && docker compose version" || goto :docker
wsl.exe --cd ~ --exec bash -c "set -eu; url=https://github.com/PythonSharpov/auto_file_research.git; if [ ! -e auto_file_research ]; then git clone --branch main $url auto_file_research; fi; cd auto_file_research; git remote get-url origin | grep -Fxq $url || { echo 'Проверьте каталог ~/auto_file_research и origin.'; exit 1; }; exec ./afr start"
if errorlevel 1 goto :stop
exit /b 0

:linux
echo Нужен дистрибутив Ubuntu в WSL2 с обычным пользователем и Git.
echo В PowerShell выполните wsl --install -d Ubuntu-24.04
echo Если Windows запросит перезагрузку, перезагрузитесь, затем откройте Ubuntu.
echo Создайте пользователя и выберите Ubuntu по умолчанию в WSL.
goto :stop

:docker
echo Запустите Docker Desktop и включите интеграцию с Ubuntu.
echo Settings - Resources - WSL Integration
:stop
echo Справка: https://github.com/PythonSharpov/auto_file_research#readme
pause
exit /b 1

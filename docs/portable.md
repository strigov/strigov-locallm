# locallm · Быстрый запуск

Распакуйте весь архив. Внутри есть хост, утилита `ggufinfo` и файл запуска. Установите llama.cpp и скачайте совместимую модель GGUF отдельно.

- **Windows x64**. Если предыдущий хост запущен, завершите его через меню у часов. Запустите `Start.cmd`, откройте панель через значок у часов. Настройки хранятся в `%LOCALAPPDATA%\locallm`. Для обновления установленной версии можно заменить только `locallm-host.exe` в папке установки, сохранив прежний путь автозапуска.
- **macOS, экспериментальная версия**. Для Apple Silicon выберите `arm64`, для Intel — `amd64`. Откройте `Start.command` в Terminal. Панель появится в браузере. Оставьте терминал открытым, для выхода нажмите Ctrl+C. После принудительного завершения хоста через SIGKILL процесс модели может остаться в памяти. Настройки хранятся в `~/Library/Application Support/locallm`. Поддерживается исполняемый файл `llama-server` из llama.cpp. Значок в трее, Strata и мониторинг NVIDIA доступны в Windows.

В панели выберите «Добавить рантайм», укажите каталог с программой `llama-server` (в Windows — `llama-server.exe`) и папку с моделями. Добавьте модель из этой папки. Для повторного открытия локальной панели запустите файл запуска ещё раз.

При первом запуске `--init` создаёт `locallm.yaml` с адресом `127.0.0.1:8080`. Существующие настройки сохраняются. Локальный API доступен по адресу `http://127.0.0.1:8080/v1`. Ключ клиента находится в `keys.txt`, ключ администратора — в `admin-key.txt`. Храните их в тайне.

Сборки без подписи издателя и нотариального заверения Apple. ОС может запросить подтверждение или заблокировать запуск. Сверьте SHA-256 архива с файлом `SHA256SUMS` на странице релиза.

---

# Quick start

Extract the entire archive. Install llama.cpp and get a GGUF model separately.

- **Windows x64**. Quit any running host from the system tray. Run `Start.cmd` and open the panel from the tray. Settings live in `%LOCALAPPDATA%\locallm`. To keep the autostart path when updating an installation, replace the installed `locallm-host.exe` in place.
- **macOS, experimental**. Choose `arm64` for Apple Silicon or `amd64` for Intel. Open `Start.command` in Terminal. The panel opens in your browser. Keep Terminal open and press Ctrl+C to quit. Force-killing the host with SIGKILL may leave the model process running. Settings live in `~/Library/Application Support/locallm`. Use the executable `llama-server` from llama.cpp. The system tray, Strata and NVIDIA monitoring are Windows features.

In the panel, add a runtime, select the folder containing `llama-server` (Windows uses `llama-server.exe`) and the models folder. Add a GGUF model from that folder. Run the launcher again to reopen the local panel.

On first launch, `--init` creates a loopback-only configuration if absent. Use `http://127.0.0.1:8080/v1` with the client key in `keys.txt`. Keep this and the separate administrative key in `admin-key.txt` private.

These builds have no publisher signature or Apple notarization. Your OS may prompt or block startup. Verify the archive against `SHA256SUMS` on the release page.

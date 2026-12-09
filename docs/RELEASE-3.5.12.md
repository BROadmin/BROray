# BROray 3.5.12-r19

Выпуск для Keenetic и Netcraze с Entware. Поддерживаются ARM64, ARMv7, MIPS и MIPSel.

## Что изменилось

- В каталоге 70 готовых BAT-наборов. Для загрузки доступен резервный источник. Улучшена обработка занятых и прерванных проверок каталога.
- Проверка резерва сохраняет текущий профиль. Когда заканчивается окно автоматического повтора, WebUI предлагает запустить проверку вручную.
- Запоздавший ответ проверки больше не показывает ошибку поверх уже полученного успешного результата.
- В журнале отображается источник автоматической проверки резервирования и восстановления резерва после обновления подписки.

## Обновление установленного BROray

Откройте WebUI, перейдите на страницу «BROray» и в карточке «Обновление и переустановка» нажмите «Проверить обновление», затем «Установить обновление». После обновления проверьте версию 3.5.12, ревизию r19 и статус VPN. При запуске новой версии доступ к WebUI и VPN может кратковременно прерваться.

## Чистая установка

Подготовьте Entware и выполните обе строки в одном сеансе его терминала с правами root. Первая задаёт Stable и резервный источник на GitHub. Вторая проверяет SHA-256 скрипта перед запуском. Затем установщик выбирает архив Entware и проверяет его SHA-256.

```sh
export BRORAY_REPOS='https://api.brovibe.cloud/releases/broray/channels/stable https://github.com/BROadmin/BROray/releases/download/v3.5.12'
(set -f; f=$(mktemp /tmp/broray.XXXXXX) || exit; trap 'rm -f "$f"' 0; for u in $BRORAY_REPOS; do curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 8 -m 25 -o "$f" -- "$u/install-broray-3.5.12-r19.sh" && echo "5829a853e128933131c3941dc0a59bf9aa10fb392d097da73f867bb9727dad10  $f" | sha256sum -c - && { /opt/bin/ash "$f"; exit $?; }; done; echo 'Нет установщика с верным SHA-256.' >&2; exit 1)
```

[Руководство по установке](https://docs.brovibe.cloud/broray/start/) · [Обновление](https://docs.brovibe.cloud/broray/update/) · [Манифест Stable](https://api.brovibe.cloud/releases/broray/channels/stable/manifest.json) · [Исходники r19](https://github.com/BROadmin/BROray/tree/v3.5.12-r19)

# Установка BROray 3.5.11-r21

## Чистая установка

Установка предназначена для роутера с подготовленным Entware, на котором BROray ещё нет. Откройте терминал Entware с правами root и выполните обе строки в одном сеансе. Первая задаёт основной Stable и резервный GitHub. Вторая проверяет SHA-256 скрипта перед запуском. Установщик выбирает архив для вашей архитектуры и проверяет его SHA-256.

```sh
export BRORAY_REPOS='https://api.brovibe.cloud/releases/broray/channels/stable https://github.com/BROadmin/BROray/releases/download/v3.5.11'
(set -f; f=$(mktemp /tmp/broray.XXXXXX) || exit; trap 'rm -f "$f"' 0; for u in $BRORAY_REPOS; do curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 8 -m 25 -o "$f" -- "$u/install-broray-3.5.11-r21-kn-arch.sh" && echo "7fd4660640778d49c0ebb9263cbad4d77aa6a040b3ffcb44322593ecf7944dea  $f" | sha256sum -c - && { /opt/bin/ash "$f"; exit $?; }; done; echo 'Нет установщика с верным SHA-256.' >&2; exit 1)
```

[Полная инструкция по установке](installation.md) · [Обновление с 3.5.0 и новее](update.md)

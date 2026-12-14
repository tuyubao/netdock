#!/usr/bin/env bash
# Bootstrap a fresh Debian / Ubuntu VPS. The sole host dependency is Docker Engine with Compose.
set -euo pipefail
cd "$(dirname "$0")/../.."
if ((EUID != 0)); then echo "请以 root 运行此脚本。" >&2; exit 1; fi
if ! docker compose version >/dev/null 2>&1; then
    # shellcheck disable=SC1091
    source /etc/os-release
    case "$ID" in
        debian|ubuntu) ;;
        *) echo "请先安装 Docker Engine 和 Compose v2。" >&2; exit 1 ;;
    esac
    export DEBIAN_FRONTEND=noninteractive
    apt-get update
    if command -v docker >/dev/null; then
        if apt-cache show docker-compose-plugin >/dev/null 2>&1; then
            apt-get install -y docker-compose-plugin
        else
            apt-get install -y docker-compose-v2
        fi
    else
        apt-get install -y --no-install-recommends ca-certificates curl
        install -d -m 0755 /etc/apt/keyrings
        curl -fsSL "https://download.docker.com/linux/$ID/gpg" -o /etc/apt/keyrings/docker.asc
        chmod 0644 /etc/apt/keyrings/docker.asc
        echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/$ID ${UBUNTU_CODENAME:-$VERSION_CODENAME} stable" >/etc/apt/sources.list.d/docker.list
        apt-get update
        apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
    fi
fi
docker info >/dev/null
docker compose config -q
docker compose build prepare
docker compose up -d --no-build --wait --wait-timeout 240
echo '服务已就绪。若为首次部署，请创建管理员。'
echo 'docker compose exec -u netdock netdock netdock admin create --username admin --config /var/lib/netdock/config.json'

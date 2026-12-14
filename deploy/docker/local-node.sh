#!/usr/bin/env bash
# Provision a new Agent only after its owner generates a one-use enrollment token.
set -euo pipefail
cd "$(dirname "$0")/../.."
umask 077
if (( EUID != 0 )); then echo "请使用 root 运行。" >&2; exit 1; fi
state=$(docker compose exec -T netdock sh -c 'test -f /var/lib/netdock/config.json' && docker inspect "$(docker compose ps -q netdock)" --format '{{range .Mounts}}{{if eq .Destination "/var/lib/netdock"}}{{.Source}}{{end}}{{end}}')
[[ "$state" == /*/control ]] || { echo "无法定位控制端数据目录。" >&2; exit 1; }
state=${state%/control}
if [[ -e "$state/agent/identity/agent.key" ]]; then echo "本机已有 Agent 身份，已保留原配置。" >&2; exit 1; fi
node=$(docker compose exec -T prepare jq -er '.management_node_id // empty' /input.json) || {
    echo "请先在配置中填写 management_node_id，并重建 prepare 和 netdock 容器。" >&2; exit 1;
}
[[ "$node" =~ ^[A-Za-z0-9_-]{1,80}$ ]] || exit 1
origin=$(docker compose exec -T prepare jq -er '.public_base_url | sub("/$"; "")' /input.json)
[[ "$origin" =~ ^https://[A-Za-z0-9.-]+$ ]] || exit 1
install -d -m 700 -o 10001 -g 10001 "$state/agent"
# Use a disposable Alpine container. No host zip utility or system service required.
docker compose run --rm -T --no-deps --entrypoint sh gateway -ec '
case "$(uname -m)" in
 x86_64) arch=64; sum=0eec3ed4163c273d8c8bf821f7d219e257921cf584aa3fb970715e458e631978 ;;
 aarch64) arch=arm64-v8a; sum=d1304946c486d98e6b886e9b931eaaaebb23835b30e217638037b7f2721d4e9c ;;
 *) exit 1 ;;
esac
cd /tmp
wget -q -O core.zip "https://github.com/XTLS/Xray-core/releases/download/v26.10.21/Xray-linux-$arch.zip"
echo "$sum  core.zip" | sha256sum -c - >&2
unzip -p core.zip xray
' >"$state/xray.new"
chmod 755 "$state/xray.new"
mv "$state/xray.new" "$state/xray"
cat >"$state/agent.json" <<JSON
{"data_dir":"/var/lib/netdock-agent","node_id":"$node","control_url":"$origin:9443","enrollment_token_file":"/var/lib/netdock-agent/enroll.token","xray_binary_path":"/usr/local/bin/xray"}
JSON
chown 10001:10001 "$state/agent.json"
read -r -s -p '一次性注册 token: ' token
printf '\n'
trap 'rm -f "$state/agent/enroll.token"' EXIT
printf '%s' "$token" >"$state/agent/enroll.token"
unset token
chown 10001:10001 "$state/agent/enroll.token"
docker compose --profile local-node run --rm -T --no-deps agent agent enroll --config /etc/netdock-agent/config.json
if ! grep -q '^COMPOSE_PROFILES=' .env 2>/dev/null; then printf '\nCOMPOSE_PROFILES=local-node\n' >>.env; fi
docker compose --profile local-node up -d --no-build agent

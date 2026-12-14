#!/bin/sh
set -eu

source_config=/etc/netdock/config.json
data_dir=/var/lib/netdock
keys_dir="$data_dir/keys"
tls_dir="$data_dir/tls"
control_tls_dir="$data_dir/control-tls"
config_file="$data_dir/config.json"
secret_file="$data_dir/session-secret"

umask 077
mkdir -p "$keys_dir" "$tls_dir" "$control_tls_dir"

if [ ! -f "$keys_dir/master.1.key" ]; then
    openssl rand 32 > "$keys_dir/master.1.key"
fi

configured_secret=$(jq -er '.session_secret // empty' "$source_config" 2>/dev/null || true)
if [ -n "$configured_secret" ] && [ "$configured_secret" != "__AUTO__" ]; then
    session_secret=$configured_secret
elif [ -f "$secret_file" ]; then
    session_secret=$(cat "$secret_file")
else
    session_secret=$(openssl rand -hex 32)
    printf '%s' "$session_secret" > "$secret_file"
fi

if [ "${#session_secret}" -lt 32 ]; then
    echo "session_secret must contain at least 32 bytes" >&2
    exit 1
fi

public_base_url=$(jq -er '.public_base_url // empty' "$source_config" 2>/dev/null || true)
agent_dns=$(printf '%s' "$public_base_url" | sed -nE 's#^https://([^/:]+)(:[0-9]+)?$#\1#p')
[ -n "$agent_dns" ] || agent_dns=localhost
case "$agent_dns" in
    *[!A-Za-z0-9.-]*|'')
        echo "public_base_url must contain a valid DNS hostname" >&2
        exit 1
        ;;
esac

agent_cert="$control_tls_dir/server.crt"
agent_key="$control_tls_dir/server.key"
if [ "${NETDOCK_PUBLIC_TLS:-}" = 1 ]; then
    agent_dns=$(printf '%s' "$public_base_url" | sed -E 's#^https://##;s#/$##' | tr '[:upper:]' '[:lower:]')
    agent_cert="/leaf/$agent_dns.crt"
    agent_key="/leaf/$agent_dns.key"
    echo "Waiting for HTTPS certificate for $agent_dns"
    until [ -s "$agent_cert" ] && [ -s "$agent_key" ]; do sleep 2; done
elif [ ! -f "$agent_cert" ] || [ ! -f "$agent_key" ]; then
    openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 365 \
        -subj "/CN=$agent_dns" \
        -addext "subjectAltName=DNS:$agent_dns,DNS:localhost,IP:127.0.0.1" \
        -keyout "$agent_key" -out "$agent_cert"
fi

jq \
    --arg secret "$session_secret" \
    --arg cert "$agent_cert" \
    --arg key "$agent_key" \
    '.session_secret = $secret
     | .agent_tls_cert_file = $cert
     | .agent_tls_key_file = $key' \
    "$source_config" > "$config_file"

chmod 0600 "$config_file" "$secret_file" "$keys_dir/master.1.key" "$agent_cert" "$agent_key" 2>/dev/null || true
chown -R netdock:netdock "$data_dir"
if [ "${NETDOCK_PUBLIC_TLS:-}" != 1 ]; then
    rm -f /tmp/netdock-nginx.pid
    gosu netdock nginx -c /etc/netdock/nginx.conf
fi
exec gosu netdock "$@"

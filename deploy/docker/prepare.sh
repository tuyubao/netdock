#!/bin/sh
set -eu
rm -f /site/Caddyfile
domain=$(jq -er '.public_base_url | ascii_downcase | capture("^https://(?<host>[a-z0-9.-]+)/?\\z").host' /input.json)
if ! jq -e '.public_base_url | startswith("https://")' /input.json >/dev/null ||
   ! printf '%s' "$domain" | grep -Eq '^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$' ||
   [ "${#domain}" -gt 253 ]; then
    echo "Set public_base_url to https://your.domain in config.docker.json" >&2
    exit 1
fi
mkdir -p /site/html/assets
cp -R /usr/share/netdock/html/assets/. /site/html/assets/
for icon in favicon.svg favicon.ico apple-touch-icon.png; do
    cp "/usr/share/netdock/html/$icon" "/site/html/$icon.new"
    mv "/site/html/$icon.new" "/site/html/$icon"
done
cp /usr/share/netdock/html/index.html /site/index.new
mv /site/index.new /site/html/index.html
sed "s/DOMAIN/$domain/g" /deploy/Caddyfile >/site/Caddyfile.new
mv /site/Caddyfile.new /site/Caddyfile

# Keep ACME account keys outside the application and the local Agent.
umask 077
chown 10001:10001 /leaf
chmod 0700 /leaf
prefix="/data/caddy/certificates/acme-v02.api.letsencrypt.org-directory/$domain/$domain"
while :; do
    if [ -s "$prefix.crt" ] && [ -s "$prefix.key" ]; then
        if ! cmp -s "$prefix.crt" "/leaf/$domain.crt" || ! cmp -s "$prefix.key" "/leaf/$domain.key"; then
            cp "$prefix.crt" /leaf/.cert
            cp "$prefix.key" /leaf/.key
            openssl x509 -in /leaf/.cert -noout -checkhost "$domain" | grep -q 'does match'
            openssl x509 -in /leaf/.cert -pubkey -noout >/tmp/cert.pub
            openssl pkey -in /leaf/.key -pubout >/tmp/key.pub
            if cmp -s /tmp/cert.pub /tmp/key.pub; then
                chown 10001:10001 /leaf/.cert /leaf/.key
                mv /leaf/.key "/leaf/$domain.key"
                mv /leaf/.cert "/leaf/$domain.crt"
                echo "Updated TLS certificate for $domain"
            fi
        fi
        sleep 60
    else
        sleep 3
    fi
done

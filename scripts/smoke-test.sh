#!/usr/bin/env bash
# End-to-end test of a built image with a real WireGuard client:
#   scripts/smoke-test.sh <new-image> [previous-image]
# With a previous image the data volume is created by it first, so the upgrade
# path and an already distributed client configuration are tested too.
set -euo pipefail

NEW="$1"
OLD="${2:-}"
NET=wgsmoke
VOL=wgsmoke-data
PW='Smoke-Test-Pass-123!'
TMP=$(mktemp -d)

fail() {
    echo "::error::smoke test: $1"
    echo "--- panel log ---"; docker logs wgp 2>&1 | tail -60 || true
    exit 1
}
cleanup() {
    docker rm -f wgp wgc >/dev/null 2>&1 || true
    docker volume rm "$VOL" >/dev/null 2>&1 || true
    docker network rm "$NET" >/dev/null 2>&1 || true
    rm -rf "$TMP"
}
trap cleanup EXIT

start_panel() {
    docker rm -f wgp >/dev/null 2>&1 || true
    docker run -d --name wgp --network "$NET" \
        --cap-add NET_ADMIN --device /dev/net/tun \
        --sysctl net.ipv4.ip_forward=1 --sysctl net.ipv4.conf.all.src_valid_mark=1 \
        -v "$VOL:/data" -e WG_HOST=wgp -e WG_PUBLIC_PORT=51820 -e ADMIN_PASSWORD="$PW" \
        -e TAILSCALE_AUTO_UPDATE=false -e WIREGUARD_AUTO_UPDATE=false "$1" >/dev/null
    wait_panel
}
wait_panel() {
    for _ in $(seq 60); do
        docker exec wgp curl -sf http://localhost:1881/api/health >/dev/null 2>&1 && break
        sleep 1
    done
    docker exec wgp curl -sf http://localhost:1881/api/health >/dev/null || fail "panel did not become healthy"
    TOKEN=$(api POST /auth/login "{\"username\":\"ndo4me\",\"password\":\"$PW\"}" | jq -r .access_token)
    [ -n "$TOKEN" ] && [ "$TOKEN" != null ] || fail "login failed"
}
api() { # method path [json]
    docker exec wgp curl -sf -X "$1" "http://localhost:1881/api/v1$2" \
        -H "Authorization: Bearer ${TOKEN:-}" -H 'Content-Type: application/json' ${3:+-d "$3"}
}
connect() { # client config file
    docker cp "$1" wgc:/tmp/client.conf
    docker exec wgc sh -ec '
        ip link del wg0 2>/dev/null || true
        ip link add wg0 type wireguard
        grep -vE "^(Address|DNS) *=" /tmp/client.conf > /tmp/wg.conf
        wg setconf wg0 /tmp/wg.conf
        ip addr add "$(sed -n "s/^Address *= *//p" /tmp/client.conf)" dev wg0
        ip link set wg0 up
        ip route add 10.8.0.0/24 dev wg0' || fail "client could not set up the tunnel"
    for _ in $(seq 20); do
        docker exec wgc ping -c1 -W1 10.8.0.1 >/dev/null 2>&1 && return 0
    done
    fail "client cannot reach 10.8.0.1 through the tunnel"
}
lookup() { docker exec wgc dig +time=3 +tries=2 "$@" @10.8.0.1; }
# Output is captured before matching: with pipefail, "cmd | grep -q" can fail
# although it matched.
has() { grep -q -- "$1" <<<"$2"; }
check_dns() { # label
    for proto in +notcp +tcp; do
        has 'status: NXDOMAIN' "$(lookup "$proto" blocked.smoke.test)" || fail "$1: blocked domain not blocked ($proto)"
        [ "$(lookup "$proto" +short www.aaa.smoke.test)" = 192.0.2.10 ] || fail "$1: A record rule not answered ($proto)"
        ok=
        for _ in 1 2 3 4 5; do
            has 'status: NOERROR' "$(lookup "$proto" example.com || true)" && ok=1 && break
            sleep 2
        done
        [ -n "$ok" ] || fail "$1: forwarded query failed ($proto)"
    done
}

docker network create "$NET" >/dev/null
docker volume create "$VOL" >/dev/null
docker run -d --name wgc --network "$NET" --cap-add NET_ADMIN alpine:3.22 sleep 900 >/dev/null
docker exec wgc apk add -q --no-cache wireguard-tools iproute2 bind-tools

if [ -n "$OLD" ]; then
    start_panel "$OLD"
    IP=$(api POST /peers '{"name":"smoke"}' | jq -r .assigned_ip)
    api GET "/peers/$IP/config" > "$TMP/old.conf"
    docker stop -t 40 wgp >/dev/null
    start_panel "$NEW"
    has "\"$IP\"" "$(api GET /peers)" || fail "client lost in the upgrade"
else
    start_panel "$NEW"
    IP=$(api POST /peers '{"name":"smoke"}' | jq -r .assigned_ip)
fi
api GET "/peers/$IP/config" > "$TMP/new.conf"
grep -qx 'DNS = 10.8.0.1' "$TMP/new.conf" || fail "new client configuration does not use 10.8.0.1"
[ "$(api GET /dns | jq -r .stats.listening)" = true ] || fail "DNS server is not listening: $(api GET /dns | jq -r .stats.error)"
api POST /dns/rules '{"domain":"blocked.smoke.test","action":"block"}' >/dev/null
api POST /dns/rules '{"domain":"aaa.smoke.test","action":"address","target":"192.0.2.10"}' >/dev/null

if [ -n "$OLD" ]; then
    connect "$TMP/old.conf" # a configuration handed out before the upgrade
    check_dns "old client configuration"
fi
connect "$TMP/new.conf"
check_dns "tunnel"

# Internet traffic is forwarded out of the tunnel (NAT)
docker exec wgc ip route add 1.1.1.1/32 dev wg0
ok=
for _ in 1 2 3 4 5; do
    docker exec wgc dig +tcp +time=3 +tries=1 example.com @1.1.1.1 >/dev/null 2>&1 && ok=1 && break
    sleep 2
done
[ -n "$ok" ] || fail "no internet through the tunnel"

# Never reachable outside the tunnel
ETH=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' wgp)
if docker exec wgc dig +time=2 +tries=1 example.com "@$ETH" >/dev/null 2>&1; then
    fail "DNS server answers outside the VPN"
fi

docker restart -t 40 wgp >/dev/null
wait_panel
connect "$TMP/new.conf"
check_dns "after restart"

LOGS=$(docker logs wgp 2>&1)
if grep -qiE '^panic:|recovered from panic' <<<"$LOGS"; then fail "panic in the panel log"; fi
has 'dns: listening on 10.8.0.1:53' "$LOGS" || fail "no listening line in the log"
echo "::notice::smoke test passed: tunnel, DNS over UDP and TCP on 10.8.0.1:53, rules, forwarding, restart${OLD:+, upgrade from $OLD}"

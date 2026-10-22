#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
# Checks frontend/api.php on PHP's development server against a stub
# backend: every answer of api/backend-health, unknown endpoints and the
# PHP version floor. A PHP warning, notice or deprecation fails the run.
# Needs PHP at the floor that api.php names.
#
#   sh test/frontend.sh
#   docker run --rm -v "$PWD:/repo:ro" php:8.5-cli sh /repo/test/frontend.sh
set -u
SRC=$(cd "$(dirname "$0")/../frontend" && pwd) || exit 1

PORT=${PORT:-8095}
W=$(mktemp -d)
pids=
trap 'kill $pids 2>/dev/null; wait; rm -rf "$W"' EXIT

fails=0
ok()   { echo "ok    $1"; }
fail() { echo "FAIL  $1"; fails=$((fails + 1)); }
check() {
    label=$1; shift
    if "$@" >/dev/null 2>&1; then ok "$label"; else fail "$label"; fi
}
# expect <label> <url> <status> <body> [<header line pattern>]
expect() {
    s=$(curl -s -D "$W/h" -o "$W/b" -w '%{http_code}' "$2")
    b=$(cat "$W/b")
    if [ "$s" = "$3" ] && [ "$b" = "$4" ] && { [ -z "${5:-}" ] || tr -d '\r' < "$W/h" | grep -qix "$5"; }; then
        ok "$1"
    else
        fail "$1 (got $s $b)"
    fi
}
# serve <dir> <port> <api.php sed expression>: api.php, changed by the
# expression, on the development server
serve() {
    mkdir "$W/$1"
    sed "$3" "$SRC/api.php" > "$W/$1/api.php"
    (cd "$W/$1" && exec php -d error_reporting=-1 -d log_errors=1 -d error_log="$W/errors.log" \
        -S "127.0.0.1:$2" api.php) >/dev/null 2>&1 &
    pids="$pids $!"
}

# The stub backend answers /health as $W/mode says: ok, busy or garbage.
cat > "$W/stub.php" <<'EOF'
<?php
$mode = trim((string)@file_get_contents(__DIR__ . '/mode'));
header('Content-Type: application/json');
if ($mode === 'busy') {
    http_response_code(429);
    header('Retry-After: 30');
    echo '{"busy":true}';
} elseif ($mode === 'garbage') {
    echo 'not json';
} else {
    echo '{"status":"ok"}';
}
EOF
echo ok > "$W/mode"
(cd "$W" && exec php -S "127.0.0.1:$PORT" stub.php) >/dev/null 2>&1 &
stub=$!
pids="$pids $stub"

U="http://127.0.0.1:$((PORT + 1))"
N="http://127.0.0.1:$((PORT + 2))"
O="http://127.0.0.1:$((PORT + 3))"
serve up   $((PORT + 1)) "s|^define('MC_BACKEND', '[^']*');|define('MC_BACKEND', 'http://127.0.0.1:$PORT');|"
serve none $((PORT + 2)) "s|^define('MC_BACKEND', '[^']*');|define('MC_BACKEND', '');|"
serve old  $((PORT + 3)) "s|^define('MC_PHP_MIN', '[^']*');|define('MC_PHP_MIN', '99.0.0');|"
for u in "http://127.0.0.1:$PORT" "$U" "$N" "$O"; do
    i=0
    while [ "$i" -lt 30 ] && [ "$(curl -s -o /dev/null -w '%{http_code}' "$u/api/nope")" = 000 ]; do
        sleep 1; i=$((i + 1))
    done
done

php -v | head -1
check "syntax" php -l "$SRC/api.php"

echo "== api/backend-health"
H='{"error":"health not known yet"}'
D='{"error":"upstream unreachable"}'
expect "unknown endpoint -> 404"     "$U/api/nope" 404 '{"error":"unknown endpoint"}'
expect "script by name -> 404"       "$U/api.php" 404 '{"error":"unknown endpoint"}'
expect "no copy yet -> 503"          "$U/api/backend-health" 503 "$H" 'Retry-After: 7'
expect "copy of the health, with age" "$U/api/backend-health" 200 '{"status":"ok"}' 'Age: [0-9]*'
echo busy > "$W/mode"; rm -f "$W/up/.health.json"
expect "no copy yet -> 503"          "$U/api/backend-health" 503 "$H"
expect "busy backend -> 429, Retry-After" "$U/api/backend-health" 429 '{"busy":true}' 'Retry-After: 30'
echo garbage > "$W/mode"; rm -f "$W/up/.health.json"
expect "no copy yet -> 503"          "$U/api/backend-health" 503 "$H"
expect "no JSON -> 502"              "$U/api/backend-health" 502 "$D" 'Age: [0-9]*'
kill "$stub"; rm -f "$W/up/.health.json"
expect "no copy yet -> 503"          "$U/api/backend-health" 503 "$H"
expect "backend down -> 502"         "$U/api/backend-health" 502 "$D" 'Age: [0-9]*'
expect "no backend -> 503"           "$N/api/backend-health" 503 '{"error":"no backend configured"}'

echo "== PHP version floor"
expect "PHP below the floor -> 500"  "$O/api/backend-health" 500 '{"error":"PHP 99.0.0 or newer required"}'
expect "every endpoint -> 500"       "$O/api/nope" 500 '{"error":"PHP 99.0.0 or newer required"}'

echo "== PHP log"
if [ -s "$W/errors.log" ]; then fail "no warnings or deprecations"; cat "$W/errors.log"; else ok "no warnings or deprecations"; fi

echo
if [ "$fails" -eq 0 ]; then echo "all checks passed"; else echo "$fails check(s) failed"; exit 1; fi

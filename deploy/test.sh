#!/usr/bin/env bash
# Starts the whole demo in Docker and checks it from outside. It uses its own
# project name, ports and volumes, and removes only those at the end.
#
# It builds the image from this folder. With TAG set, it downloads and checks
# that published image instead.
set -euo pipefail
cd "$(dirname "$0")"

source=(--build)
[ -z "${TAG:-}" ] || source=(--no-build --pull always)
export DOMAIN=localhost HTTP_PORT=18080 HTTPS_PORT=18443 TAG=${TAG:-test}
compose() { docker compose -p durakv-test "$@"; }
work=$(mktemp -d)
cleanup() {
  status=$?
  [ $status = 0 ] || compose logs --tail 30
  compose down -v --timeout 20 >/dev/null 2>&1
  rm -rf "$work"
  exit $status
}
trap cleanup EXIT

site=https://localhost:$HTTPS_PORT
# -k: for localhost, Caddy makes a certificate that nobody knows.
get() { curl -ksS --max-time 15 -b "$work/jar" -c "$work/jar" "$@"; }
run() { get "$site/api/command" --json "{\"command\": \"$1\"}"; }
check() { # name, text, pattern
  if [[ $2 == *$3* ]]; then echo "ok: $1"; else echo "FAILED: $1: got: $2"; exit 1; fi
}
wait_healthy() {
  for _ in $(seq 60); do
    get -f "$site/health" >/dev/null 2>&1 && return
    sleep 0.5
  done
  echo "FAILED: never healthy"; exit 1
}

compose up -d "${source[@]}" --quiet-pull
wait_healthy
check "page over HTTPS" "$(get "$site/")" "Crash server"
check "HTTP goes to HTTPS" "$(get -o "$work/x" -w '%{http_code} %{redirect_url}' "http://localhost:$HTTP_PORT/")" "308 https://localhost"
check "memory limit" "$(get "$site/api/stats")" '"max_memory_bytes":67108864'
check "save" "$(run 'SET name DuraKV')" '"OK"'
check "secure cookie" "$(grep session "$work/jar")" "TRUE"
check "crash" "$(get -X POST "$site/api/crash")" "recovery_ms"
check "data after a crash" "$(run 'GET name')" '"DuraKV"'

compose kill >/dev/null 2>&1 # SIGKILL for everything, like a power cut for the programs
compose up -d >/dev/null 2>&1
wait_healthy
check "data after killing the containers" "$(run 'GET name')" '"DuraKV"'
compose down --timeout 20 >/dev/null 2>&1
compose up -d >/dev/null 2>&1
wait_healthy
check "data after replacing the containers" "$(run 'GET name')" '"DuraKV"'

gateway=$(compose ps -q gateway)
check "gateway has no public port" "[$(docker port "$gateway")]" "[]"
check "not root" "$(docker inspect -f '{{.Config.User}}' "$gateway")" "65532"
start=$SECONDS
compose stop gateway >/dev/null 2>&1
check "clean stop" "$(docker inspect -f 'exit={{.State.ExitCode}}' "$gateway")" "exit=0"
[ $((SECONDS - start)) -lt 15 ] || { echo "FAILED: stopping took too long"; exit 1; }
compose start gateway >/dev/null 2>&1
wait_healthy

# A visitor who invents addresses must still meet the limit of one address.
codes=$(for i in $(seq 60); do echo "-H X-Forwarded-For:6.6.6.$i"; done |
  xargs -P 20 -L 1 curl -ks -o /dev/null -w '%{http_code}\n' "$site/api/command" --json '{"command":"GET a"}')
check "invented addresses" "$codes" "429"
echo "all checks passed"

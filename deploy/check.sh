#!/usr/bin/env bash
# Checks a running demo from outside, as a visitor would use it:
#
#   deploy/check.sh https://durakv.onrender.com
set -euo pipefail

site=${1:?usage: $0 <address of the site>}
site=${site%/}
wait=${WAIT:-180} # seconds; a sleeping site needs about a minute
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() { echo "FAILED: $*"; exit 1; }
# Each visitor has their own file for the cookie.
as() { curl -sS --max-time 30 -b "$work/$1" -c "$work/$1" "${@:2}"; }
run() { as "$1" "$site/api/command" -H "Content-Type: application/json" -d "{\"command\": \"$2\"}"; }
expect() { # what, got, text that must be in it
  [[ $2 == *"$3"* ]] || fail "$1: got: ${2:0:300}"
  echo "ok: $1"
}

start=$SECONDS
# The text matters: while a site wakes up, its host may answer with a page.
until [[ $(curl -s --max-time 30 "$site/health" || true) == *'"status":"ok"'* ]]; do
  ((SECONDS - start < wait)) || fail "no healthy answer from $site within $wait s"
  sleep 3
done
echo "ok: healthy after $((SECONDS - start)) s"

value="check-$RANDOM$RANDOM"
expect "page" "$(as one "$site/")" "Crash server"
expect "save" "$(run one "SET check $value")" '"OK"'
expect "read" "$(run one "GET check")" "\"$value\""
expect "another visitor can't read it" "$(run two "GET check")" '"null"'
if [[ $site == https:* ]]; then
  expect "secure cookie" "$(awk '$6 == "session" {print "secure=" $4}' "$work/one")" "secure=TRUE"
fi

crash=$(as one -X POST "$site/api/crash")
if [[ $crash == *"less than a minute ago"* ]]; then
  echo "skipped: crash, because a visitor has just used it"
else
  expect "crash, $crash" "$crash" "recovery_ms"
  expect "data after the crash" "$(run one "GET check")" "\"$value\""
fi
echo "all checks passed"

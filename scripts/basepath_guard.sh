#!/usr/bin/env bash
# Fails when one of Gofer's scripts navigates, or reads the current route,
# in a way assets/js/basepath.js cannot put the base path on. Requests made
# through fetch, XHR, EventSource, htmx, history, window.open and the element
# setters are covered by basepath.js, and the server rewrites the URLs of the
# pages it renders, so those need no rule here. Markup a script builds as a
# string is not covered, so markup-url finds the URLs written into it, unless
# goferURL( follows on the line. A line that is right as it is says so with
# a "basepath-guard: ok" comment. scripts/basepath_codemod.sh fixes most hits.
#
# usage: scripts/basepath_guard.sh [git revision]   (default: the working tree)
set -uo pipefail
cd "$(dirname "$0")/.."
rev=${1:-}

list() {
  if [ -n "$rev" ]; then git ls-tree -r --name-only "$rev" assets/js; else ls assets/js/*.js; fi |
    grep -E '\.js$' | grep -v -e '\.min\.js$' -e '/htmx' -e '/floating_ui' -e '/basepath\.js$' -e '/sw\.js$' -e '/notification-avatar\.js$'
}
show() { if [ -n "$rev" ]; then git show "$rev:$1"; else cat "$1"; fi; }

rules=(
  'nav-assign|(?<![\w.])(?:window\.|document\.|top\.|parent\.)?location\.href\s*=(?!=)'
  'nav-call|(?<![\w.])(?:window\.|document\.)?location\.(?:assign|replace)\('
  'nav-location|(?<![\w.])(?:window|document)\.location\s*=(?!=)'
  'path-read|(?<![\w.])(?:window\.)?location\.pathname(?!\s*=(?!=))'
  'url-path-read|(?<![\w.])(?<!goferPath\()(?!(?:window|location)\b)[A-Za-z_]\w*\.pathname\b(?!\s*=(?!=))'
  'frame-nav|\.contentWindow\.location\.(?:assign|replace)\((?!goferURL\()'
  'origin-url|location\.origin\s*\+(?!\s*goferURL\()'
  "markup-url|(?<![\\w-])(?:src|href|action|formaction|poster)=\\\\?[\"'][\"']\\s*\\+(?!.*goferURL\\()"
)

total=0
for rule in "${rules[@]}"; do
  name=${rule%%|*}
  re=${rule#*|}
  n=0
  for f in $(list); do
    hits=$(show "$f" | RE="$re" FILE="$f" perl -ne 'print "$ENV{FILE}:$.: $_" if /$ENV{RE}/ && !/basepath-guard: ok/')
    if [ -n "$hits" ]; then
      n=$((n + $(printf '%s\n' "$hits" | wc -l)))
      printf '%s\n' "$hits" | cut -c1-200
    fi
  done
  printf '%-14s %s\n' "$name" "$n"
  total=$((total + n))
done
echo "total $total"
[ "$total" -eq 0 ]

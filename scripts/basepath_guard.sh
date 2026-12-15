#!/usr/bin/env bash
# Fails when one of Gofer's scripts navigates, or reads the current route,
# in a way assets/js/basepath.js cannot put the base path on. Requests made
# through fetch, XHR, EventSource, htmx, history, window.open, page
# notifications and the element setters are covered by basepath.js, and the
# server rewrites the URLs of the pages it renders, so those need no rule
# here. Markup a script builds as a string is not covered, so markup-url
# finds the URLs written into it, unless goferURL( follows on the line. A
# line that is right as it is says so with a "basepath-guard: ok" comment.
# scripts/basepath_codemod.sh fixes most hits.
# cookie-path finds cookies a script sets for the whole site: they must use
# goferCookiePath, the path the server moves its own cookies to.
# url-selector finds CSS selectors that compare an address the server writes
# the path on, such as a form's action, with a root path: under the path they
# match nothing. Select such elements by a data-* attribute instead.
#
# usage: scripts/basepath_guard.sh [git revision]   (default: the working tree)
# BASEPATH_GUARD_DIR, an absolute path, checks that folder of the working tree
# instead of assets/js; scripts/test-basepath-guard.cjs uses it.
set -uo pipefail
cd "$(dirname "$0")/.."
rev=${1:-}
dir=${BASEPATH_GUARD_DIR:-assets/js}

# The component scripts in components/ go into the shadcn-templ bundle, so
# they are checked with assets/js, unless BASEPATH_GUARD_DIR names one folder.
list() {
  if [ -n "$rev" ]; then
    git ls-tree -r --name-only "$rev" assets/js components | grep -v '^components/.*/.*/'
  elif [ -n "${BASEPATH_GUARD_DIR:-}" ]; then
    ls "$dir"/*.js 2>/dev/null
  else
    ls assets/js/*.js components/*/*.js 2>/dev/null
  fi |
    grep -E '\.js$' | grep -v -e '\.min\.js$' -e '/htmx' -e '/floating_ui' -e '/shadcn-templ-' -e '/basepath\.js$' -e '/sw\.js$' -e '/notification-avatar\.js$'
}
show() { if [ -n "$rev" ]; then git show "$rev:$1"; else cat "$1"; fi; }

rules=(
  'nav-assign|(?<![\w.])(?:window\.|document\.|self\.|top\.|parent\.)?location\.href\s*=(?!=)'
  'nav-call|(?<![\w.])(?:window\.|document\.|self\.|top\.|parent\.)?location\.(?:assign|replace)\('
  'nav-location|(?<![\w.$?&-])(?<!var )(?<!let )(?<!const )(?:(?:window|document|self|top|parent)\.)?location\s*=(?!=)'
  'cookie-path|(?i)\bpath=/'
  'path-read|(?<![\w.])(?:window\.)?location\.pathname(?!\s*=(?!=))'
  'url-path-read|(?<![\w.])(?<!goferPath\()(?!(?:window|location)\b)[A-Za-z_]\w*\.pathname\b(?!\s*=(?!=))'
  'frame-nav|\.contentWindow\.location\.(?:assign|replace)\((?!goferURL\()'
  'origin-url|location\.origin\s*\+(?!\s*goferURL\()'
  "markup-url|(?<![\\w-])(?:src|href|action|formaction|poster)=\\\\?[\"'][\"']\\s*\\+(?!.*goferURL\\()"
  "url-selector|\\[(?:href|src|action|formaction|poster)\\s*[\\^\$*~|]?=\\s*\\\\?[\"']/"
)

files=$(list)
if [ -z "$files" ]; then
  echo "no scripts found under $dir: nothing was checked"
  exit 1
fi

total=0
for rule in "${rules[@]}"; do
  name=${rule%%|*}
  re=${rule#*|}
  n=0
  for f in $files; do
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

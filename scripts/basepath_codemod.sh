#!/usr/bin/env bash
# Rewrites Gofer's scripts for a base path (see assets/js/basepath.js):
# navigations go through goferNav, and reads of the current route through
# goferPath(). Run it after an upstream merge when scripts/basepath_guard.sh
# fails, then review the diff: it is safe to run more than once.
set -euo pipefail
cd "$(dirname "$0")/.."

files=$(ls assets/js/*.js | grep -v -e '\.min\.js$' -e '/htmx' -e '/floating_ui' -e '/basepath\.js$' -e '/sw\.js$')
# The notification worker's helper runs in the service worker, without basepath.js.
page_files=$(echo "$files" | grep -v '/notification-avatar\.js$')

# 1. window.location.href = X, an assignment only
perl -pi -e 's/(?<![\w.])window\.location\.href(\s*=(?!=))/goferNav.href$1/g' $files
# 2. window.location.assign( and window.location.replace(
perl -pi -e 's/(?<![\w.])window\.location\.(assign|replace)\(/goferNav.$1(/g' $files
# 3. reads of the current path, except where both sides of a comparison are
#    addresses the browser resolved
perl -pi -e 'next if /new URL\(href, window\.location\.href\)\.pathname === window\.location\.pathname/; s/(?<![\w.])(?:window\.)?location\.pathname(?!\s*=(?!=))/goferPath()/g' $files
# 4. the path of a URL object, which Gofer's routers read as a root path
perl -pi -e 's/(?<![\w.])(?<!goferPath\()(?!(?:window|location|goferPath)\b)([A-Za-z_]\w*)\.pathname\b(?!\s*=(?!=))/goferPath($1.pathname)/g' $page_files
# 5. a frame's location replaced with a variable
perl -pi -e 's/\.contentWindow\.location\.replace\((\w+)\)/.contentWindow.location.replace(goferURL($1))/g' $page_files
# 6. a parenthesised URL's path handed to a router
perl -pi -e 's/isSectionPath\(mode, new URL\(address, location\.href\)\.pathname\)/isSectionPath(mode, goferPath(new URL(address, location.href).pathname))/' assets/js/app.js

git diff --numstat -- assets/js | awk '{ added += $1 } END { print "lines changed in assets/js: " added + 0 }'

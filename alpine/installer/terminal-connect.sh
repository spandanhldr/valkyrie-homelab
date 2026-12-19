#!/bin/sh
set -eu
[ "$(id -un)" = bubun ] || exit 1
export HOME=/home/bubun USER=bubun LOGNAME=bubun
cd "$HOME"
exec /usr/bin/tmux new-session -A -s valkyrie-web

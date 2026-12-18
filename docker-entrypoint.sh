#!/bin/sh
set -eu

# 只初始化专属数据挂载目录，不跟随符号链接。
initialize_directory() {
  target="$1"
  [ ! -L "$target" ] &&
    mkdir -p "$target" &&
    find "$target" -type d -exec chown signin:signin {} + -exec chmod u+rwx {} + &&
    find "$target" -type f -exec chown signin:signin {} + -exec chmod u+rw {} +
}

if [ "$(id -u)" = "0" ]; then
  if ! initialize_directory /app/data; then
    echo "Cannot initialize /app/data permissions for UID 10001. Check that the mount is writable." >&2
    exit 1
  fi
  exec su-exec signin:signin workbuddy-signin-go "$@"
fi

exec workbuddy-signin-go "$@"

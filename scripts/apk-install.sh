#!/bin/sh
set -eu

# Prefer the base image's repositories. Retry transient index/download errors
# before using the mirror, without changing the final image's repository list.
if apk add --no-cache "$@"; then
    exit 0
fi
echo "Retrying Alpine package installation in 3 seconds" >&2
sleep 3
if apk add --no-cache "$@"; then
    exit 0
fi

echo "Retrying Alpine package installation via mirrors.tencent.com" >&2
repos=$(mktemp)
trap 'rm -f "$repos"' EXIT
sed 's|dl-cdn\.alpinelinux\.org|mirrors.tencent.com|g' /etc/apk/repositories > "$repos"
apk --repositories-file "$repos" add --no-cache "$@"

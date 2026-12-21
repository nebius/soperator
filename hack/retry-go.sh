#!/bin/sh
for delay in 2 4; do
    if go "$@"; then
        exit 0
    fi
    printf 'Retrying go %s in %ss\n' "$*" "$delay" >&2
    sleep "$delay"
done
exec go "$@"

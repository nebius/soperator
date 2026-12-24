#!/bin/bash

set -euxo pipefail

echo "[$(date)] Drop /dev/shm (POSIX shared memory)"

SHM_DIR="/mnt/jail/dev/shm"
# find passes the names to rm in batches; a shell glob puts all of them on one command line, which fails with
# "Argument list too long" when /dev/shm holds many files.
find "$SHM_DIR" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} + || true
echo "[$(date)] Entries left in /dev/shm: $(find "$SHM_DIR" -mindepth 1 -maxdepth 1 | wc -l)"

exit 0

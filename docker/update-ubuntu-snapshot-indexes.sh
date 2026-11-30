#!/bin/sh
set -eu

rm -rf /var/lib/apt/lists/*
for delay in 0 5 15; do
    sleep "$delay"
    if timeout --kill-after=5s 180s apt-get -o APT::Update::Error-Mode=any update; then
        exit 0
    fi
done
echo "Could not load complete signed Ubuntu snapshot indexes after three attempts" >&2
exit 1

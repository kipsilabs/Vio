#!/usr/bin/env bash
# Vio core verification: the virtual library (Stremio / altmount manifests and
# the core resolver), the virtual playback handlers, the playback planner and
# the Jellyfin virtual playback wiring. Every upstream adoption slice and every
# merge touching these surfaces must pass this before it lands; a playback
# change also needs the full playback matrix against its branch image.
# Commands assume the repository root is the cwd.
set -euo pipefail

echo "== virtual library (altmount, resolver, stream, quality, prowlarr, monitor) =="
go test -count=1 ./internal/virtuallibrary/...

echo "== remote stream URL and probe helpers =="
go test -count=1 ./internal/remotestream/...

echo "== virtual playback handlers =="
go test -count=1 ./internal/api/handlers -run 'Virtual|Stream|Playback|Remote'

echo "== playback planner and scenario flows =="
go test -count=1 ./internal/playback/...

echo "== jellycompat virtual playback wiring =="
go test -count=1 ./internal/jellycompat/...

echo "Vio core verification passed."

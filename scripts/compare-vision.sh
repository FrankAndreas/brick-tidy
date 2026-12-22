#!/usr/bin/env bash
# Compares the picture code in Go with Python's on the same invented photos: the number and order of bricks must match,
# boxes may differ by 2 px, color channels by 3, color_distance by 0.05; crops and AI photos are the same bytes.
#   scripts/compare-vision.sh [work folder]     (kept when given; otherwise a temporary one, removed afterwards)
# Python runs in the released image (pinned, without network), Go through scripts/go-dev.sh.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python_image="ghcr.io/frankandreas/brick-tidy@sha256:a9540230926249684050857f8557d674b062f500c7a5b7e602c2832d07452f13"

if [ $# -gt 0 ]; then
    mkdir -p "$1"
    work="$(cd "$1" && pwd)"
    rm -rf "$work/photos" "$work/python-crops" "$work/go-crops"
else
    work="$(mktemp -d)"
    trap 'rm -rf "$work"' EXIT
fi
mkdir -p "$work/data" "$work/go-crops" "$work/python-crops"

python() {
    docker run --rm -i --network none --user "$(id -u):$(id -g)" \
        -e AI_PROVIDER=none -e DATA_DIR=/work/data -e PYTHONPATH=/app/backend \
        -v "$work":/work -v "$root/scripts/compare_vision.py":/compare_vision.py:ro \
        "$python_image" python /compare_vision.py "$@"
}
go_dump() {
    GO_DIR=backend-go GO_DEV_ARGS="--network none -v $work:/work" "$root/scripts/go-dev.sh" \
        go run ./cmd/visiondump "$@"
}

python photos /work/photos
python pairs >"$work/pairs.json"

# Python's and Go's parts run at the same time.
python dump /work/photos /work/python-crops >"$work/python.json" &
dump=$!
python distances <"$work/pairs.json" >"$work/python-distances.json" &
distances=$!
go_dump -photos /work/photos -crops /work/go-crops >"$work/go.json"
go_dump -distances <"$work/pairs.json" >"$work/go-distances.json"
wait "$dump"
wait "$distances"

python compare /work/python.json /work/go.json /work/python-distances.json /work/go-distances.json

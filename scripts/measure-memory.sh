#!/usr/bin/env bash
# The memory and time both backends use, measured the same way, one after the other: each in its image, with a catalog
# of realistic size (invented), at rest 30 s after the start, during 5 uploads of one 12 MP photo of 8 bricks (AI off,
# Brickognize unreachable) and 30 s after. Then once, Go only, a set identification of three such photos with an AI on
# (unreachable too), which prepares them for it.
#   scripts/measure-memory.sh
# GO_IMAGE, PYTHON_IMAGE: images to use instead of building backend-go's and pulling the pinned Python one.
# The containers are in a network that leads nowhere; they, it, the image built here and the data are removed at the end.
# Run it while nothing else uses the machine.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python_image="${PYTHON_IMAGE:-$(sed -nE 's/^python_image="(.*)"$/\1/p' "$root/scripts/compare-vision.sh")}"
name="brick-tidy-memory-$$"
tmp="$(mktemp -d)"
built=""
cleanup() {
    docker rm -f "$name" >/dev/null 2>&1 || true
    docker network rm "$name" >/dev/null 2>&1 || true
    if [ -n "$built" ]; then docker rmi "$built" >/dev/null 2>&1 || true; fi
    rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

if [ -z "${GO_IMAGE:-}" ]; then
    built="$name-go:latest"
    docker build -q -t "$built" -f "$root/backend-go/Dockerfile" "$root" >/dev/null
fi
go_image="${GO_IMAGE:-$built}"

# The catalog: 1.5 million inventory lines, about 160 MB of database. Set 1000-1 has 300 of them.
python3 - "$tmp" <<'PY'
import random, sys
from pathlib import Path

out, rng = Path(sys.argv[1]) / "rebrickable", random.Random(1)
out.mkdir()
def write(name, header, rows):
    with (out / f"{name}.csv").open("w") as f:
        f.write(header + "\n")
        f.writelines(row + "\n" for row in rows)
colors = 260
write("colors", "id,name,rgb,is_trans", (f"{i},Color {i},{rng.randrange(1 << 24):06X},f" for i in range(colors)))
parts = [f"{3000 + i}" for i in range(60000)]
write("parts", "part_num,name,part_cat_id", (f"{p},Brick number {p} with a name of usual length,{rng.randrange(70)}" for p in parts))
write("sets", "set_num,name,year,theme_id,num_parts,img_url",
      (f"{1000 + i}-1,Invented set {i},{1980 + i % 46},{i % 600},300,https://cdn.example.org/media/sets/{1000 + i}-1.jpg" for i in range(25000)))
write("inventories", "id,version,set_num", (f"{i + 1},1,{1000 + i}-1" for i in range(25000)))
def lines():
    for inventory in range(1, 25001):
        for _ in range(300 if inventory == 1 else 60):
            part, color = rng.choice(parts), rng.randrange(colors)
            yield f"{inventory},{part},{color},{rng.randrange(1, 9)},f,https://cdn.example.org/media/parts/elements/{rng.randrange(10**7)}.jpg"
write("inventory_parts", "inventory_id,part_num,color_id,quantity,is_spare,img_url", lines())
write("inventory_minifigs", "inventory_id,fig_num,quantity", (f"{i},fig-{i:06},1" for i in range(1, 25001, 3)))
write("part_relationships", "rel_type,child_part_num,parent_part_num", (f"M,{rng.choice(parts)},{rng.choice(parts)}" for _ in range(35000)))
PY
docker run --rm --network none --user "$(id -u):$(id -g)" -v "$tmp":/work -v "$root/scripts/compare_vision.py":/compare_vision.py:ro \
    -e PYTHONDONTWRITEBYTECODE=1 "$python_image" python /compare_vision.py measure-photo /work/photo.jpg
docker network create --internal "$name" >/dev/null

mib() { awk -v bytes="$1" 'BEGIN { printf "%.0f", bytes / 1048576 }'; }
state() {  # <when>: what the running container uses
    local anon peak hwm stats
    stats="$(docker stats --no-stream --format '{{.MemUsage}}' "$name" | cut -d/ -f1)"
    anon="$(docker exec "$name" awk '$1 == "anon" { print $2 }' /sys/fs/cgroup/memory.stat)"
    peak="$(docker exec "$name" cat /sys/fs/cgroup/memory.peak)"
    hwm="$(docker exec "$name" awk '/^VmHWM:/ { print $2 * 1024 }' /proc/1/status)"
    printf '  %-22s docker stats %-10s anon %4s MiB   peak so far: memory.peak %4s MiB, VmHWM %4s MiB\n' \
        "$1" "$stats" "$(mib "$anon")" "$(mib "$peak")" "$(mib "$hwm")"
}
start() {  # <image> <data> <option>...
    local image="$1" data="$2"
    shift 2
    docker run -d --name "$name" --network "$name" --user "$(id -u):$(id -g)" -v "$data:/data" \
        -e BRICKOGNIZE_URL=http://127.0.0.1:1/ -e BRICKOGNIZE_SETS_URL=http://127.0.0.1:1/ "$@" "$image" >/dev/null
    address="http://$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$name"):8080"
    for _ in $(seq 100); do
        if curl -fsS -o /dev/null --noproxy '*' "$address/api/status" 2>/dev/null; then return; fi
        sleep 0.2
    done
    docker logs "$name" >&2
    return 1
}
request() { curl -sS --noproxy '*' -o /dev/null -w "$1" "${@:2}"; }

measure() {  # <title> <image> <import command>...
    local title="$1" image="$2" data="$tmp/data-$1" began took
    shift 2
    mkdir -p "$data"
    cp -R "$tmp/rebrickable" "$data/"
    began=$(date +%s)
    docker run --rm --network none --user "$(id -u):$(id -g)" -v "$data:/data" "$image" "$@" >/dev/null
    echo "$title (image $(($(docker image inspect -f '{{.Size}}' "$image") / 1000000)) MB; catalog import $(($(date +%s) - began)) s," \
        "database $(($(stat -c %s "$data/brick_tidy.sqlite3") / 1000000)) MB)"
    start "$image" "$data" -e AI_PROVIDER=none
    sleep 30
    state "at rest (30 s)"
    [ "$(request '%{http_code}' -H 'Content-Type: application/json' -d '{"set_num": "1000"}' "$address/api/projects")" = 201 ]
    took=""
    for _ in 1 2 3 4 5; do
        took+=" $(request '%{http_code}:%{time_total}' -F "file=@$tmp/photo.jpg" "$address/api/projects/1/photos")"
    done
    echo "  5 uploads (status:s)  $took"
    state "right after"
    sleep 30
    state "30 s after uploads"
    echo "  project and photo list: $(request '%{time_total}' "$address/api/projects/1") s, $(request '%{time_total}' "$address/api/projects/1/photos") s"
    docker rm -f "$name" >/dev/null
}

measure Python "$python_image" python /app/scripts/import_rebrickable.py
measure Go "$go_image" import-catalog

echo "Go, three 12 MP photos to /api/sets/identify with an AI on"
start "$go_image" "$tmp/data-Go" -e AI_PROVIDER=claude -e ANTHROPIC_API_KEY=sk-ant-invented -e ANTHROPIC_BASE_URL=http://127.0.0.1:1
sleep 3
state "before"
echo "  identify (status:s)    $(request '%{http_code}:%{time_total}' -F "files=@$tmp/photo.jpg" -F "files=@$tmp/photo.jpg" \
    -F "files=@$tmp/photo.jpg" "$address/api/sets/identify")"
state "right after"
sleep 30
state "30 s after"

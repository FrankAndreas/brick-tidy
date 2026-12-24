#!/usr/bin/env bash
# Tests scripts/nas-update.sh with real containers: updates, the switch between the Python and the Go backend, updates
# that go wrong or are cut off, and nights without news. Each case looks at the running image, the projects in the
# database and the exit code.
#   scripts/test-nas-update.sh [case...]      (default: all; the names are at the end of this file)
# PART=2/3: only the second of three parts (they can run at once).
# GO_IMAGE and PYTHON_IMAGE: images to use instead of building the Dockerfile and pulling the last Python image, which is
# the way back in docs/deploy-nas.md; NAS_UPDATE: another script to test.
#
# Needs Docker and python3. Everything has names of this run alone: the compose project, the containers, the networks,
# the images (<run>/...) and a temporary folder; no port is published. All of it is removed at the end, also after a
# failure. The script under test runs "docker" through a stand-in (below) that pulls from a pretend registry and prunes
# nothing.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
script="$(realpath "${NAS_UPDATE:-$root/scripts/nas-update.sh}")"
run="brick-tidy-update-test-$$"

tmp=""
remove_containers() { # not "compose down": a case may have left things that it doesn't know of
    local things
    things=$(docker ps -aq --filter "label=com.docker.compose.project=$run")
    # shellcheck disable=SC2086  # ids, split on purpose
    [ -z "$things" ] || docker rm -f -v $things >/dev/null 2>&1 || true
}
cleanup() {
    local things
    trap '' INT TERM    # a second one must not leave half of it
    remove_containers
    things=$(docker network ls -q --filter "label=com.docker.compose.project=$run")
    # shellcheck disable=SC2086
    [ -z "$things" ] || docker network rm $things >/dev/null 2>&1 || true
    things=$(docker images --format '{{.Repository}}:{{.Tag}}' | grep "^$run/" || true)
    # shellcheck disable=SC2086
    [ -z "$things" ] || docker rmi $things >/dev/null 2>&1 || true
    [ -z "$tmp" ] || rm -rf "$tmp"
}
# Before the first build, so a failure from here on leaves nothing
trap cleanup EXIT
trap 'exit 130' INT TERM
tmp="$(mktemp -d)"
app="$tmp/$run"    # the app folder; compose names the project after it
bin="$tmp/bin"
mkdir -p "$app" "$bin"

# --- images --------------------------------------------------------------------------------------------------------
# Each has a name that stays; the names in the compose file are moved between them, as a pull does. Every one is built
# on top (a label makes it an image of its own), so no tag of the images it comes from is touched.

image_id() { docker image inspect -f '{{.Id}}' "$1"; }
derive() { # <name> <from> [Dockerfile lines, with files from $tmp/broken]
    printf 'FROM %s\nLABEL test=%s\n%s\n' "$2" "$1" "${3:-}" | docker build -q -t "$run/$1" -f - "$tmp/broken" >/dev/null
}
base() { # <name> <image given or empty> <Dockerfile to build, from the repository's root>
    local from="$2"
    if [ -z "$from" ]; then
        from="$run/built-$1"
        docker build -q -t "$from" -f "$root/$3" "$root" >/dev/null
    fi
    derive "$1" "$from"
}
echo "== Images"
mkdir "$tmp/broken"
# Versions that never get healthy: "rename" changes a project and then answers nothing, "wreck" overwrites the
# database, "crash" ends at once
cat > "$tmp/broken/broken.sh" <<'EOF'
change() { perl -0777 -e 'open F, "+<", "/data/brick_tidy.sqlite3" or die; binmode F; $_ = <F>; '"$1"'; seek F, 0, 0; print F $_; close F'; }
case "$1" in
    rename) change 's/Annika/Kaputt/g'; exec sleep 600 ;;
    wreck) change '$_ = "x" x length'; exec sleep 600 ;;
    crash) exit 1 ;;
esac
EOF
# The last one published (sha-9ad1b12); Python can't be built any more
base python "${PYTHON_IMAGE:-ghcr.io/frankandreas/brick-tidy@sha256:9d397bc18311200c7e632a4c06dfdfe380b11fc5668b358bc870751075c794f2}" ""
base go "${GO_IMAGE:-}" Dockerfile
derive python2 "$run/python"
derive go2 "$run/go"
for how in rename wreck crash; do
    derive "go-$how" "$run/go" "COPY broken.sh /broken.sh
ENTRYPOINT [\"sh\", \"/broken.sh\"]
CMD [\"$how\"]"
done
derive python-crash "$run/python" 'CMD ["false"]'

# --- docker, as the script sees it -----------------------------------------------------------------------------------
# The file "fault" says what goes wrong in this run of the script; "registry" holds what is published.

real_docker="$(command -v docker)"
cat > "$bin/docker" <<EOF
#!/usr/bin/env bash
tmp="$tmp" docker="$real_docker" run="$run"
EOF
cat >> "$bin/docker" <<'EOF'
fault=$(cat "$tmp/fault" 2>/dev/null)
called="docker $*"
line="${called%%$'\n'*}"
printf '%s\n' "$line" >> "$tmp/calls"
# "cut <n> <pattern>": at the nth call like this one, everything of the script dies at once, as when the power fails
read -r what count pattern <<<"$fault"
if [ "$what" = cut ] && [[ "$line" =~ $pattern ]] && [ "$(grep -cE -- "$pattern" "$tmp/calls")" = "$count" ]; then
    read -r _ _ _ _ group _ < "/proc/$$/stat"
    kill -9 -- "-$(cat "$tmp/group")" "-$group"
fi
case "$fault:$called" in
    pull-fails:*" pull "*) echo "made to fail" >&2; exit 1 ;;
    # Only on this machine: the pretend registry moves the names, as a pull does
    *"docker compose pull "*|*"docker pull "*)
        while read -r name id; do "$docker" tag "$id" "$name"; done < "$tmp/registry"
        exit 0 ;;
    # Would remove other projects' images as well
    *" image prune "*) exit 0 ;;
    # A copy that is cut off without an error
    cut-backup:*"backup -"*) "$docker" "$@" | head -c 20000; exit 0 ;;
    restore-fails:*"restore -"*) cat >/dev/null; echo "made to fail" >&2; exit 1 ;;
    # Someone starts a project just before the app is stopped
    late-write:"docker stop "*) "$tmp/late-write" >&2 ;;
esac
# The container's name in this run
exec "$docker" "${@/name=^brick-tidy\$/name=^$run\$}"
EOF
chmod +x "$bin/docker"

# --- the app -----------------------------------------------------------------------------------------------------------
# What the family has in the database: projects, written into the database's own file, which both backends use.

cat > "$tmp/add-project" <<EOF
#!/usr/bin/env bash
set -euo pipefail
python3 -I -c '
import sqlite3, sys
db = sqlite3.connect(sys.argv[1], timeout=20)
db.execute("INSERT INTO projects (name, set_num) VALUES (?, ?)", (sys.argv[2], "1-1"))
db.commit()
' "$app/data/brick_tidy.sqlite3" "\$1"
EOF
printf '#!/usr/bin/env bash\nexec "%s/add-project" Late\n' "$tmp" > "$tmp/late-write"
chmod +x "$tmp/add-project" "$tmp/late-write"

projects_in_file() { # <database>
    python3 -I -c '
import sqlite3, sys
rows = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True).execute("SELECT name FROM projects ORDER BY id")
print(*(name for name, in rows))
' "$1" 2>/dev/null || echo "(unreadable)"
}
projects() { projects_in_file "$app/data/brick_tidy.sqlite3"; }
projects_in() { # <a backup>
    gunzip -c "$1" > "$tmp/copy.db"
    projects_in_file "$tmp/copy.db"
}

repo() { # <name in the compose file: python or go> -> the image's name of this run
    case "$1" in python) echo "$run/brick-tidy" ;; go) echo "$run/brick-tidy/backend-go" ;; esac
}
publish() { # <image> <python|go>: the registry's name stands for this image from now on
    local name
    name="$(repo "$2"):latest"
    sed -i "\|^$name |d" "$tmp/registry"
    echo "$name $(image_id "$run/$1")" >> "$tmp/registry"
}
name_image() { # <python|go>: the one line of the compose file that the switch changes
    sed -i "/^  brick-tidy:/,\$ s|image: .*|image: $(repo "$1"):latest|" "$app/compose.yaml"
}

compose() { (cd "$app" && docker compose -p "$run" "$@"); }
cid() { compose ps -a -q brick-tidy | head -n1; }
of() { docker inspect -f "$1" "$(cid)"; }

wait_up() {
    local until=$((SECONDS + 90))
    while [ "$(of '{{.State.Health.Status}}')" != healthy ]; do
        [ $SECONDS -lt $until ] || { docker logs --tail 40 "$run" >&2; echo "the app doesn't start" >&2; exit 1; }
        sleep 0.5
    done
}

# A compose file: the repository's one for the NAS, with the names of this run, no published port and a faster
# healthcheck; "gate" is the shape of the family hub's one, with a second service in front and brick-tidy on two
# networks of its own
write_compose() { # <nas|gate>
    if [ "$1" = nas ]; then
        sed -e "s|ghcr.io/frankandreas/brick-tidy|$run/brick-tidy|" -e "s|container_name: .*|container_name: $run|" \
            -e '/^    ports:/,+1d' -e 's|^    restart: unless-stopped|    healthcheck:\n      interval: 2s\n&|' \
            "$root/docker-compose.nas.yml" > "$app/compose.yaml"
    else
        cat > "$app/compose.yaml" <<EOF
services:
  gate:
    image: $run/go:latest
    container_name: $run-gate
    entrypoint: ["sleep", "3600"]
    healthcheck:
      disable: true
    stop_grace_period: 1s
    networks: [default, inside]
    depends_on: [brick-tidy]
  brick-tidy:
    image: $run/brick-tidy:latest
    container_name: $run
    user: "\${PUID:-1000}:\${PGID:-1000}"
    volumes:
      - ./data:/data
    env_file: .env
    environment:
      DATA_DIR: /data
    healthcheck:
      interval: 2s
    networks: [inside, outbound]
    restart: unless-stopped
networks:
  default:
  inside:
    internal: true
  outbound:
EOF
    fi
}

prepare() { # <image> <python|go> [nas|gate]: the app folder and what is published, nothing started
    local name id
    remove_containers
    rm -rf "${app:?}" "$tmp/fault" "$tmp/calls"
    mkdir -p "$app/data"
    cp "$script" "$app/nas-update.sh"
    write_compose "${3:-nas}"
    printf 'PUID=%s\nPGID=%s\n' "$(id -u)" "$(id -g)" > "$app/.env"
    : > "$tmp/registry"
    publish python python
    publish go go
    publish "$1" "$2"
    while read -r name id; do docker tag "$id" "$name"; done < "$tmp/registry"
    name_image "$2"
}
start() { # <image> <python|go> [nas|gate]: the app, healthy, with Annika's project, and nothing updated yet
    echo "   - starting with $1"
    prepare "$@"
    compose up -d >/dev/null 2>&1
    wait_up
    "$tmp/add-project" Annika
}

update() { # [fault] [option]...: runs the script; its output in $tmp/output, its exit code in $code
    echo "${1:-}" > "$tmp/fault"
    shift || true
    : > "$tmp/calls"
    code=0
    # In a process group of its own, as from a terminal
    set -m
    (cd / && PATH="$bin:$PATH" HEALTH_TIMEOUT="${timeout:-30}" exec bash "$app/nas-update.sh" "$@") </dev/null >"$tmp/output" 2>&1 &
    set +m
    echo $! > "$tmp/group"
    { wait $! || code=$?; } 2>/dev/null
    : > "$tmp/fault"
}

failed=0
bad() { echo "   FAIL: $*"; failed=$((failed + 1)); case_failed=1; }
same() { if [ "$2" = "$3" ]; then echo "   ok: $1"; else bad "$1: \"$2\", not \"$3\""; fi; }
says() { if grep -qF -- "$1" "$tmp/output"; then echo "   ok: says \"$1\""; else bad "doesn't say \"$1\""; fi; }
exits() { same "${2:-}exit code" "$code" "$1"; }
runs() { same "the app runs the image $1" "$(of '{{.Image}}')" "$(image_id "$run/$1")"; }
healthy() { same "Docker's healthcheck" "$(of '{{.State.Health.Status}}')" healthy; }
named() { same "the name $1 stands for the image $2" "$(image_id "$1")" "$(image_id "$run/$2")"; }
restarts() { of '{{.Id}} {{.State.StartedAt}} {{.RestartCount}}'; }
backups() { find "$app/db-backups" -name 'brick-tidy-*.gz' | wc -l; }
newest_backup() { find "$app/db-backups" -name 'brick-tidy-*.gz' | sort | tail -n 1; }
# Nothing in the data folder belongs to anyone but the app's user (a container run as root would leave such files)
owned() { same "no file of another user in the data folder" "$(find "$app/data" ! -user "$(id -u)" | wc -l)" 0; }
nothing_left() {
    same "no update is still open" "$(find "$app/db-backups" -name '*.txt' ! -name 'FAILED-IMAGE.txt' | wc -l)" 0
    same "no lock and no half backup is left" \
        "$(find "$app" -maxdepth 2 \( -name '.update.lock*' -o -name '.partial' \) | wc -l)" 0
    same "no one-off container is left" \
        "$(docker ps -aq --filter "label=com.docker.compose.project=$run" --filter label=com.docker.compose.oneoff=True | wc -l)" 0
}

# --- the cases -------------------------------------------------------------------------------------------------------

nothing_new() {
    local before which
    for which in "python python" "go go"; do
        # shellcheck disable=SC2086  # words, split on purpose
        start $which
        before=$(restarts)
        update
        exits 0
        says "Up to date"
        update
        exits 0 "the second time: "
        same "no restart" "$(restarts)" "$before"
        same "no backup without an update" "$(backups)" 0
        same "projects" "$(projects)" "Annika"
        nothing_left
    done
}

new_version() { # of the same backend; both kinds
    local which
    for which in "python python python2" "go go go2"; do
        read -r old name new <<<"$which"
        start "$old" "$name"
        publish "$new" "$name"
        update late-write
        exits 0
        says "Update complete"
        runs "$new"
        healthy
        same "projects" "$(projects)" "Annika Late"
        same "the backup has what was there just before" "$(projects_in "$(newest_backup)")" "Annika Late"
        named "$(repo "$name"):previous" "$old"
        owned
        nothing_left
    done
}

python_to_go_and_back() {
    local before
    start python python
    name_image go
    update late-write
    exits 0 "to Go: "
    says "Update complete"
    runs go
    healthy
    same "projects" "$(projects)" "Annika Late"
    same "backups" "$(backups)" 1
    same "the backup from Python" "$(projects_in "$(newest_backup)")" "Annika Late"
    named "$(repo go):previous" python
    owned
    nothing_left
    before=$(restarts)
    update
    exits 0 "the next night: "
    says "Up to date"
    same "the next night: no restart" "$(restarts)" "$before"
    "$tmp/add-project" Go
    sleep 1    # the next backup gets a name of its own
    name_image python
    update
    exits 0 "back to Python: "
    runs python
    healthy
    same "projects" "$(projects)" "Annika Late Go"
    same "the backup from Go" "$(projects_in "$(newest_backup)")" "Annika Late Go"
    named "$(repo python):previous" go
    owned
    nothing_left
}

plain_name() { # the plain name, once Python's, stands for Go; and a NAS that still names .../backend-go (no longer published) goes back to it
    start python python
    publish go python
    update late-write
    exits 0 "Python's name is Go now: "
    says "Update complete"
    runs go
    healthy
    same "projects" "$(projects)" "Annika Late"
    named "$(repo python):previous" python
    owned
    nothing_left
    start go go
    publish go python
    name_image python
    update
    exits 0 "the other name of the same image: "
    says "Up to date"
    runs go
    same "projects" "$(projects)" "Annika"
    nothing_left
}

broken_go() { # never healthy, after it has changed the database
    local before
    start python python
    publish go-rename go
    name_image go
    update late-write
    exits 1
    says "app not healthy"
    says "rolled back to the previous version, which is healthy"
    runs python
    healthy
    same "projects, with the old name" "$(projects)" "Annika Late"
    same "what the new version left is kept" "$(projects_in "$(find "$app/db-backups" -name 'undone-*.gz')")" "Kaputt Late"
    named "$(repo go):latest" python
    owned
    nothing_left
    # The same broken image is still published the next nights: it isn't installed again
    before=$(restarts)
    "$tmp/add-project" Next
    update
    exits 0 "the next night: "
    says "Up to date"
    says "failed here before"
    same "the next night: no restart" "$(restarts)" "$before"
    same "the next night: no new backup" "$(backups)" 1
    same "the broken one is kept under its own name" "$(docker image ls -q "$(repo go):broken" | wc -l)" 1
    named "$(repo go):latest" python
    update
    exits 0 "the night after: "
    same "the night after: no restart" "$(restarts)" "$before"
    # --force tries it again
    sleep 1
    update "" --force
    exits 1 "forced: "
    says "rolled back to the previous version, which is healthy"
    runs python
    same "projects" "$(projects)" "Annika Late Next"
    # A fixed version is installed
    publish go go
    update
    exits 0 "fixed: "
    runs go
    healthy
    same "projects" "$(projects)" "Annika Late Next"
    same "the broken one is forgotten" "$(find "$app/db-backups" -name FAILED-IMAGE.txt | wc -l)" 0
    same "and its image has no name left" "$(docker image ls -q "$(repo go):broken" | wc -l)" 0
    nothing_left
}

broken_same_backend() {
    start go go
    publish go-crash go
    update
    exits 1
    says "rolled back to the previous version, which is healthy"
    runs go
    healthy
    same "projects" "$(projects)" "Annika"
    nothing_left
}

broken_way_back() { # from Go to a Python image that doesn't start
    start go go
    publish python-crash python
    name_image python
    update
    exits 1
    says "rolled back to the previous version, which is healthy"
    runs go
    healthy
    same "projects" "$(projects)" "Annika"
    nothing_left
}

crashing_go_to_python() { # the way back from a Go backend that keeps restarting: no command can run in its container
    start go go
    publish go-crash go
    compose pull >/dev/null 2>&1 || true
    docker tag "$run/go-crash" "$(repo go):latest"
    compose up -d >/dev/null 2>&1
    name_image python
    update
    exits 0
    runs python
    healthy
    same "projects" "$(projects)" "Annika"
    owned
}

wrecked_database() {
    start python python
    publish go-wreck go
    name_image go
    update
    exits 1
    says "rolled back to the previous version, which is healthy"
    says "couldn't be copied"
    runs python
    same "projects" "$(projects)" "Annika"
    owned
    nothing_left
}

no_database() {
    local name
    for name in python go; do
        echo "   - first installation with $name"
        prepare "$name" "$name"
        update
        exits 0
        says "No database to back up yet"
        says "Update complete"
        runs "$name"
        healthy
        same "no backup" "$(backups)" 0
        owned
        nothing_left
    done
    # A running app without a database (someone has removed it): an update all the same
    start python python
    rm -f "$app"/data/brick_tidy.sqlite3*
    name_image go
    update
    exits 0
    says "No database to back up yet"
    runs go
    same "no backup" "$(backups)" 0
    # The containers were removed (docker-compose down): the database is backed up all the same
    "$tmp/add-project" Down
    compose down >/dev/null 2>&1
    sleep 1
    update
    exits 0 "after down: "
    same "after down: the backup" "$(projects_in "$(newest_backup)")" "Down"
}

app_stopped() {
    start python python
    docker stop "$run" >/dev/null
    update
    exits 1 "nothing new: "
    says "up to date, but the app is not healthy"
    same "it stays stopped" "$(of '{{.State.Running}}')" false
    name_image go
    update
    exits 0 "a new version: "
    runs go
    healthy
    same "the backup" "$(projects_in "$(newest_backup)")" "Annika"
    nothing_left
    # And a new version that is broken: the old one is started
    start go go
    docker stop "$run" >/dev/null
    publish go-rename go
    update
    exits 1 "a broken one: "
    says "rolled back to the previous version, which is healthy"
    runs go
    healthy
    same "projects" "$(projects)" "Annika"
}

failed_backup() {
    local before
    start python python
    name_image go
    update cut-backup
    exits 1
    says "database backup failed, not updating"
    runs python
    healthy
    same "nothing that looks like a backup" "$(backups)" 0
    same "projects" "$(projects)" "Annika"
    nothing_left
    # Without a new image (--force) the app isn't even restarted
    start go go
    before=$(restarts)
    update cut-backup --force
    exits 1 "forced: "
    says "database backup failed, not updating"
    same "no restart" "$(restarts)" "$before"
    nothing_left
}

failed_pull() {
    local before
    start python python
    before=$(restarts)
    update pull-fails
    exits 1
    says "docker pull failed"
    same "no restart" "$(restarts)" "$before"
    nothing_left
}

failed_restore() {
    local backup
    start python python
    publish go-rename go
    name_image go
    update restore-fails
    exits 1
    says "THE ROLLBACK FAILED TOO"
    backup=$(newest_backup)
    says "$backup"
    same "the app is stopped" "$(of '{{.State.Running}}')" false
    update
    exits 1 "the next night: "
    says "an earlier update couldn't be undone"
    says "$backup"
    same "the next night: still stopped" "$(of '{{.State.Running}}')" false
    # docs/deploy-nas.md, "Rolling back by hand": the previous image has its name back already
    (cd "$app" && cp -p data/brick_tidy.sqlite3 data/restored.db && gunzip -c "$backup" > data/restored.db &&
        rm -f data/brick_tidy.sqlite3-journal data/brick_tidy.sqlite3-wal data/brick_tidy.sqlite3-shm &&
        mv data/restored.db data/brick_tidy.sqlite3)
    compose up -d >/dev/null 2>&1
    rm "$app/db-backups/UNDO-FAILED.txt"
    wait_up
    runs python
    same "put back by hand: projects" "$(projects)" "Annika"
    update
    exits 0 "after that: "
    says "failed here before"
    runs python
    same "after that: projects" "$(projects)" "Annika"
}

cut_off_before_the_new_version() { # at the stop, and at the backup after it: nothing can have been changed
    local at
    for at in "docker stop" "docker run .*backup -"; do
        start python python
        name_image go
        update "cut 1 $at"
        exits 137 "cut at \"$at\": "
        # The next night has no registry: at least the app must be back
        update pull-fails
        exits 1 "without a registry: "
        runs python
        healthy
        update
        exits 0 "the night after: "
        runs go
        healthy
        same "projects" "$(projects)" "Annika"
        nothing_left
    done
}

cut_off_but_healthy() { # the new version had only not been waited for
    start python python
    name_image go
    update "cut 1 State\.Health"
    exits 137
    "$tmp/add-project" Later
    update
    exits 0 "the next night: "
    says "the update had succeeded"
    runs go
    same "projects" "$(projects)" "Annika Later"
    named "$(repo go):previous" python
    nothing_left
}

cut_off_broken_version() { # the next run finishes it: rolled back, and it fails, so that a mail is sent
    start python python
    publish go-rename go
    name_image go
    update "cut 1 State\.Health"
    exits 137
    # A fixed version is published by now: it must not take the changed database
    publish go go
    update
    exits 1 "the next night: "
    says "cut off"
    says "rolled back to the previous version, which is healthy"
    runs python
    healthy
    same "projects, with the old name" "$(projects)" "Annika"
    nothing_left
    update
    exits 0 "the night after: "
    runs go
    same "projects" "$(projects)" "Annika"
}

cut_off_at() { # <pattern>...: cut there in a rollback; the next run finishes it
    local at
    for at in "$@"; do
        start python python
        publish go-rename go
        name_image go
        update "cut $at"
        exits 137 "cut at \"$at\": "
        update
        exits 1 "the next run: "
        says "cut off"
        runs python
        healthy
        same "projects, with the old name" "$(projects)" "Annika"
        owned
        nothing_left
    done
}
cut_off_in_the_rollback() { # at stopping the new version, and at the old image's name
    cut_off_at "1 docker compose stop" "1 docker tag sha256.*latest"
}
cut_off_in_the_restore() { # at the database, and at the start of the old version
    cut_off_at "1 restore -" "2 docker compose up"
}

closed_terminal() { # Ctrl-C, a closed terminal and a "stop", again and again, to all of the script's process group
    start go go
    publish go-rename go
    (
        until grep -q "Stopping the app" "$app/logs/update.log" 2>/dev/null; do sleep 0.1; done
        while kill -INT -- "-$(cat "$tmp/group")" && kill -HUP -- "-$(cat "$tmp/group")" && kill -TERM -- "-$(cat "$tmp/group")"; do
            sleep 0.2
        done
    ) 2>/dev/null &
    local killer=$!
    update
    # The script goes on in a process group of its own when the shell that started it is gone
    wait $killer || true
    exits 1
    says "rolled back to the previous version, which is healthy"
    runs go
    same "projects" "$(projects)" "Annika"
    nothing_left
}

hub_gate() { # the compose file of the family hub's gate: only brick-tidy is updated
    local gate
    start python python gate
    gate=$(docker inspect -f '{{.Id}} {{.State.StartedAt}}' "$run-gate")
    name_image go
    update
    exits 0
    runs go
    healthy
    same "the backup" "$(projects_in "$(newest_backup)")" "Annika"
    same "the gate isn't touched" "$(docker inspect -f '{{.Id}} {{.State.StartedAt}}' "$run-gate")" "$gate"
    named "$run/go:latest" go
    publish go-rename go
    sleep 1
    update
    exits 1 "a broken one: "
    says "rolled back to the previous version, which is healthy"
    runs go
    same "projects" "$(projects)" "Annika"
    same "the gate isn't touched" "$(docker inspect -f '{{.Id}} {{.State.StartedAt}}' "$run-gate")" "$gate"
    owned
}

stale_lock() {
    start python python
    # As the script before this one left it, empty after a power cut; then the pid of another program
    mkdir "$app/.update.lock"
    : > "$app/.update.lock/pid"
    update
    exits 0 "an empty one: "
    ln -sfn 1 "$app/.update.lock"
    update
    exits 0 "another program's: "
    says "Taking over the lock"
    # A script that is still running: this one's, and the one before this one
    mkdir "$tmp/older"
    echo 'sleep 60; exit' > "$tmp/older/nas-update.sh"
    bash "$tmp/older/nas-update.sh" &
    local older=$!
    ln -sfn $older "$app/.update.lock"
    update
    exits 1 "a running one's: "
    says "Another update is running"
    rm "$app/.update.lock"
    mkdir "$app/.update.lock"
    echo $older > "$app/.update.lock/pid"
    update
    exits 1 "an older script's that runs: "
    says "Another update is running"
    same "its lock is still there" "$(cat "$app/.update.lock/pid")" "$older"
    kill $older
    wait $older 2>/dev/null || true
    update
    exits 0 "an older script's that ended: "
    nothing_left
    rm -rf "$tmp/older"
}

another_folder() { # a stack that was started from elsewhere is never taken over
    local before
    start python python
    before=$(restarts)
    mkdir -p "$tmp/elsewhere"
    cp "$app/compose.yaml" "$app/.env" "$app/nas-update.sh" "$tmp/elsewhere/"
    code=0
    PATH="$bin:$PATH" bash "$tmp/elsewhere/nas-update.sh" </dev/null >"$tmp/output" 2>&1 || code=$?
    exits 1
    says "belongs to the stack in $app"
    same "no restart" "$(restarts)" "$before"
    rm -rf "$tmp/elsewhere"
}

old_backups() { # the newest 5 and everything from the last 7 days stay
    local i
    start python python
    mkdir -p "$app/db-backups"
    for i in 1 2 3 4 5 6; do
        echo x | gzip > "$app/db-backups/brick-tidy-2020010$i-000000.sqlite.gz"
        touch -d "2020-01-0$i" "$app/db-backups/brick-tidy-2020010$i-000000.sqlite.gz"
    done
    name_image go
    update
    exits 0
    same "backups" "$(backups)" 5
    same "the oldest two are gone" "$(find "$app/db-backups" -name 'brick-tidy-2020010[12]-*' | wc -l)" 0
}

compose_v1_config() { # docker-compose 1.29 prints "config" in its own way (recorded, shortened): read all the same
    local found
    cat > "$tmp/config" <<'EOF'
services:
  brick-tidy:
    container_name: brick-tidy
    environment:
      DATA_DIR: /data
      image: wrong
    image: ghcr.io/frankandreas/brick-tidy/backend-go:latest
    networks:
      inside: null
  gate:
    depends_on:
      brick-tidy:
        condition: service_started
    image: caddy:2.11.9-alpine
version: '3.9'
EOF
    found=$(
        # shellcheck disable=SC2034  # read by the function
        SERVICE=brick-tidy LOG_FILE="$tmp/output"
        # shellcheck disable=SC2329  # called by the function
        compose() { cat "$tmp/config"; }
        eval "$(sed -n '/^wanted_image() {/,/^}/p' "$script")"
        wanted_image
    )
    same "the image of the service brick-tidy" "$found" "ghcr.io/frankandreas/brick-tidy/backend-go:latest"
}

help_text() {
    bash "$script" --help > "$tmp/output"
    says "Usage:"
    same "the last line" "$(tail -n 1 "$tmp/output" | cut -c1-22)" "# See docs/deploy-nas."
}

# In an order that gives three parts (every third one) of about the same length
all=(broken_go cut_off_in_the_rollback cut_off_in_the_restore
    failed_restore app_stopped cut_off_broken_version
    hub_gate wrecked_database closed_terminal
    broken_same_backend broken_way_back cut_off_before_the_new_version
    python_to_go_and_back no_database failed_backup
    new_version nothing_new crashing_go_to_python
    cut_off_but_healthy old_backups stale_lock
    failed_pull another_folder compose_v1_config
    help_text plain_name)
cases=("$@")
if [ ${#cases[@]} -eq 0 ]; then
    cases=("${all[@]}")
    if [ -n "${PART:-}" ]; then
        cases=()
        for ((i = ${PART%/*} - 1; i < ${#all[@]}; i += ${PART#*/})); do cases+=("${all[i]}"); done
    fi
fi
failures=()
for name in "${cases[@]}"; do
    echo "== $name (at ${SECONDS}s)"
    case_failed=0
    "$name"
    if [ "$case_failed" = 1 ]; then
        failures+=("$name")
        echo "   --- the script's last output:"
        tail -n 20 "$tmp/output" 2>/dev/null | sed 's/^/   /'
    fi
done
echo "== ${#cases[@]} cases in ${SECONDS}s, $failed checks failed${failures:+: ${failures[*]}}"
[ "$failed" -eq 0 ]

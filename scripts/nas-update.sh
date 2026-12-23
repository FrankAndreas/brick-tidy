#!/bin/bash
# Nightly auto-update for a Brick Tidy Docker deployment (e.g. on a Synology NAS).
#
# Pulls the app image and, only if a newer one was published or the compose file
# names another one, stops the app, backs up the SQLite database, starts the new
# version and waits until it is healthy. If it doesn't get healthy, the previous
# image and the database from just before are put back (rollback), and that
# version isn't installed again. All of this also works between the Python and
# the Go backend, in both directions. An update that was cut off (a power cut) is
# finished or undone by the next run. Without a new image it only checks that the
# app is healthy. Only the service brick-tidy is touched. The compose file and
# .env are never changed by this script.
#
# Usage:   nas-update.sh [--force] [APP_DIR]
#   APP_DIR  folder containing the compose file (compose.yaml, docker-compose.yml, ...)
#            (default: the folder this script is in)
#   --force  back up and recreate the container even if no new image was pulled
#            (e.g. after editing the compose file or .env), and try a version
#            again that was rolled back before
#
# Exit codes: 0 = up to date or updated successfully, 1 = failure (including an
#             app that isn't healthy, and an update that was rolled back).
# See docs/deploy-nas.md ("Automatic updates") for the Task Scheduler setup.

set -uo pipefail

# Task Scheduler runs with a minimal PATH; Docker lives in /usr/local/bin on DSM
export PATH="$PATH:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

SERVICE=brick-tidy
BACKUP_KEEP=5        # always keep at least the newest 5 backups
BACKUP_MIN_DAYS=7    # and every backup younger than 7 days
HEALTH_TIMEOUT=${HEALTH_TIMEOUT:-300}

FORCE=0
APP_DIR=""
for arg in "$@"; do
    case "$arg" in
        --force) FORCE=1 ;;
        -h|--help) sed -n '2,/^$/{/^#/p;}' "$0"; exit 0 ;;
        *) APP_DIR="$arg" ;;
    esac
done
APP_DIR="${APP_DIR:-$(cd "$(dirname "$0")" && pwd)}"
cd "$APP_DIR" || { echo "Cannot cd to $APP_DIR"; exit 1; }

LOG_DIR="$APP_DIR/logs"
BACKUP_DIR="$APP_DIR/db-backups"
mkdir -p "$LOG_DIR" "$BACKUP_DIR"
LOG_FILE="$LOG_DIR/update.log"

log() { echo "$(date '+%Y-%m-%d %H:%M:%S') $*" | tee -a "$LOG_FILE"; }
fail() { log "FAILED: $*"; exit 1; }

# A backup in progress: not named like a finished one (brick-tidy-*.gz), so one that
# was cut off is never kept or restored as a backup
PARTIAL="$BACKUP_DIR/.partial"

# Only one run at a time (flock isn't available everywhere). The lock is a link
# whose target is the process id: made in one step, so it is never there without
# its content, not even after a power cut. A run that was killed leaves it: it
# counts only while that process is still this script (and not this very run,
# which may have got the same id after a restart)
LOCK="$APP_DIR/.update.lock"
is_this_script() { grep -qaF "$(basename "$0")" "/proc/$1/cmdline" 2>/dev/null; }
lock_is_stale() {
    local pid
    pid=$(readlink "$LOCK")
    [ "$pid" = $$ ] || ! is_this_script "$pid"
}
if [ ! -L "$LOCK" ] && [ -e "$LOCK" ]; then
    # A folder: from an older version of this script, which may still be running
    if is_this_script "$(cat "$LOCK/pid" 2>/dev/null)"; then
        log "Another update is running (an older version of this script)"
        exit 1
    fi
    log "Taking over the lock of an update that was cut off"
    rm -rf "$LOCK"
fi
if ! ln -sn $$ "$LOCK" 2>/dev/null; then
    [ -L "$LOCK" ] || fail "cannot make the lock $LOCK"
    if lock_is_stale && rm -f "$LOCK" && ln -sn $$ "$LOCK" 2>/dev/null; then
        log "Taking over the lock of an update that was cut off"
    else
        log "Another update is running (remove $LOCK if it is stale)"
        exit 1
    fi
fi
trap 'rm -f "$PARTIAL" "$LOCK"' EXIT

compose_file=""
for f in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
    [ -f "$f" ] && { compose_file=$f; break; }
done
[ -n "$compose_file" ] || fail "no compose file (compose.yaml or docker-compose.yml) in $APP_DIR"

if docker compose version >/dev/null 2>&1; then
    COMPOSE=(docker compose)
elif command -v docker-compose >/dev/null 2>&1; then
    COMPOSE=(docker-compose)
else
    fail "neither 'docker compose' nor 'docker-compose' found"
fi

# Reuse the project name of the running stack, so a project created in the
# Container Manager UI isn't duplicated under the folder name
if [ -z "${COMPOSE_PROJECT_NAME:-}" ]; then
    app_id=$("${COMPOSE[@]}" ps -q "$SERVICE" 2>/dev/null | head -n1)
    [ -z "$app_id" ] && app_id=$(docker ps -aq --filter name='^brick-tidy$' | head -n1)
    if [ -n "$app_id" ]; then
        project=$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project" }}' "$app_id" 2>/dev/null)
        workdir=$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project.working_dir" }}' "$app_id" 2>/dev/null)
        # Never take over a stack that was started from another folder
        if [ -n "$workdir" ] && [ "$(cd "$workdir" 2>/dev/null && pwd -P)" != "$(pwd -P)" ]; then
            fail "brick-tidy belongs to the stack in $workdir, not $APP_DIR; run the script from that folder or set COMPOSE_PROJECT_NAME"
        fi
        [ -n "$project" ] && export COMPOSE_PROJECT_NAME="$project"
    fi
fi
compose() { "${COMPOSE[@]}" "$@"; }

# The app's container, running or stopped; not a one-off container ("compose
# run") that a run cut off has left behind
container() {
    local ids id
    ids=$(compose ps -a -q "$SERVICE" 2>/dev/null) || return 1
    for id in $ids; do
        [ "$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.oneoff" }}' "$id" 2>/dev/null)" = True ] && continue
        echo "$id"
        return 0
    done
    return 0
}
find_container() { cid=$(container) || fail "cannot look up the container, not updating"; }
is_running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ]; }
image_of() { docker inspect -f '{{.Image}}' "$1" 2>/dev/null; }
image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null; }

# The image the compose file names for the app. Not the one the container was made
# from: that is another one after the line was changed. Read from "compose
# config", which both composes print with two spaces per level (only the newer one
# could print the images alone)
wanted_image() {
    compose config 2>>"$LOG_FILE" | awk -v service="  $SERVICE:" -v quote="'" '
        /^[^ ]/ { in_services = ($0 == "services:") }
        /^  [^ ]/ { in_service = (in_services && $0 == service) }
        in_service && /^    image: / { gsub("[\"" quote "]", "", $2); print $2 }'
}

# The same name with another tag
tagged() { # <image> <tag>
    case "${1##*/}" in
        *:*) echo "${1%:*}:$2" ;;
        *) echo "$1:$2" ;;
    esac
}

# Wait up to $HEALTH_TIMEOUT seconds for the image's healthcheck (both images have
# their own); leaves the last status in $status
wait_healthy() {
    local deadline=$(( $(date +%s) + HEALTH_TIMEOUT ))
    status=""
    while true; do
        status=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$(container)" 2>/dev/null)
        [ "$status" = "healthy" ] && return 0
        [ "$(date +%s)" -lt "$deadline" ] || return 1
        sleep 5
    done
}
save_logs() { compose logs --tail 50 "$SERVICE" >>"$LOG_FILE" 2>&1; }

# --- backup and restore ----------------------------------------------------------------------------------------------
# A Go image has a command for both; a Python image has no such command, so its
# Python does the same. The container's own sh looks which of the two it is (both
# names will hold Go one day). Neither runs as root on the data folder.

# A consistent copy to stdout, also while the app writes; nothing without a database
# shellcheck disable=SC2016  # $0 (the Python code) is expanded by the container's sh
BACKUP_SH='if command -v brick-tidy >/dev/null 2>&1; then exec brick-tidy backup -; else exec python -c "$0"; fi'
BACKUP_PY='
import os, sqlite3, sys, tempfile
from app.config import Settings
path = Settings().db_path
if not path.exists():
    sys.exit(0)
tmp = tempfile.NamedTemporaryFile(suffix=".db", delete=False)
tmp.close()
def copy(mode):
    src = sqlite3.connect("file:%s?mode=%s" % (path, mode), uri=True, timeout=60)
    dst = sqlite3.connect(tmp.name)
    try:
        src.backup(dst)
        found = dst.execute("PRAGMA quick_check(1)").fetchone()
        if found and found[0] != "ok":
            sys.exit("The database is damaged: " + found[0])
    finally:
        dst.close()
        src.close()
try:
    copy("ro")
except sqlite3.OperationalError:
    copy("rw")    # a killed app left half a write: SQLite undoes it first, as the app does when it starts
with open(tmp.name, "rb") as f:
    sys.stdout.buffer.write(f.read())
os.unlink(tmp.name)
'
# stdin into the database; the app must be stopped
# shellcheck disable=SC2016
RESTORE_SH='if command -v brick-tidy >/dev/null 2>&1; then exec brick-tidy restore -; else exec python -c "$0"; fi'
RESTORE_PY='
import os, shutil, sqlite3, sys, tempfile
from app.config import Settings
path = str(Settings().db_path)
tmp = tempfile.NamedTemporaryFile(prefix=".brick-tidy-restore-", dir=os.path.dirname(path), delete=False)
try:
    shutil.copyfileobj(sys.stdin.buffer, tmp)
    tmp.flush()
    os.fsync(tmp.fileno())
    tmp.close()
    db = sqlite3.connect("file:%s?mode=ro" % tmp.name, uri=True)
    if db.execute("PRAGMA quick_check(1)").fetchone()[0] != "ok":
        sys.exit("The backup is damaged")
    if not db.execute("SELECT 1 FROM sqlite_master WHERE name = ?", ("projects",)).fetchone():
        sys.exit("The backup is not a Brick Tidy database")
    db.close()
    if os.path.exists(path):
        shutil.copymode(path, tmp.name)
    else:
        os.chmod(tmp.name, 0o644)
    # Files a killed app left beside the database: SQLite would apply them to the restored one
    for suffix in ("-journal", "-wal", "-shm"):
        if os.path.exists(path + suffix):
            os.unlink(path + suffix)
    os.replace(tmp.name, path)
finally:
    if os.path.exists(tmp.name):
        os.unlink(tmp.name)
'

# A backup from the image the container was made from, on the container's data,
# also while it is stopped or keeps restarting. Without a container (before the
# first start, or after "docker-compose down") one of the image in the compose file
backup_sqlite() {
    if [ -z "$cid" ]; then
        compose run --rm --no-deps -T --entrypoint sh "$SERVICE" -c "$BACKUP_SH" "$BACKUP_PY"
        return
    fi
    local image user data_dir
    image=$(image_of "$cid") || return 1
    user=$(docker inspect -f '{{.Config.User}}' "$cid") || return 1
    data_dir=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$cid" | sed -n 's/^DATA_DIR=//p' | head -n1)
    docker run --rm --network none --volumes-from "$cid" ${user:+--user "$user"} -e "DATA_DIR=${data_dir:-/data}" \
        --entrypoint sh "$image" -c "$BACKUP_SH" "$BACKUP_PY"
}

# True if the file is a whole backup. A copy that was cut off without an error is
# shorter than it says itself: SQLite keeps the page size in the bytes 16 and 17
# (1 means 65536) and the number of pages in 28 to 31. Says on stderr what is wrong
backup_is_good() {
    local file=$1 LC_ALL=C i c page pages
    local -a byte
    gzip -t "$file" || { echo "The backup is not a whole gzip file" >&2; return 1; }
    [ "$(gzip -dc "$file" | head -c 15)" = "SQLite format 3" ] \
        || { echo "The backup is not a SQLite database" >&2; return 1; }
    # Read by bash itself: not every NAS has a tool that prints bytes
    for ((i = 0; i < 32; i++)); do
        IFS= read -r -d '' -n 1 c
        printf -v c '%d' "'$c"
        byte[i]=$(( c & 255 ))
    done < <(gzip -dc "$file" 2>/dev/null | head -c 32)
    page=$(( byte[16] * 256 + byte[17] ))
    [ "$page" -ne 1 ] || page=65536
    pages=$(( ((byte[28] * 256 + byte[29]) * 256 + byte[30]) * 256 + byte[31] ))
    [ "$(gzip -dc "$file" | wc -c)" -eq $(( page * pages )) ] \
        || { echo "The backup is incomplete: not the $pages pages of $page bytes it should have" >&2; return 1; }
}

# Makes a checked backup in the file $1, which is either the whole backup or not
# made at all. Without a database it isn't made, and $backup_empty says so
make_backup() {
    backup_empty=""
    # Removed first: the rest of a run that was killed may still be writing to it
    rm -f "$PARTIAL"
    {
        backup_sqlite | gzip > "$PARTIAL" && gzip -t "$PARTIAL" || return 1
        if [ "$(gzip -dc "$PARTIAL" | head -c 1 | wc -c)" -eq 0 ]; then
            backup_empty=yes
            return 0
        fi
        backup_is_good "$PARTIAL" && mv "$PARTIAL" "$1"
    } 2>>"$LOG_FILE"
}

# Through a one-off container of the image the compose file's name stands for now
restore_sqlite() {
    backup_is_good "$1" || return 1
    gzip -dc "$1" | compose run --rm --no-deps -T --entrypoint sh "$SERVICE" -c "$RESTORE_SH" "$RESTORE_PY"
}

# --- an update that has begun ------------------------------------------------------------------------------------------
# It leaves a file with what is needed to undo it. How far it has come is the
# file's name: the next step is a rename, which needs no space on a full disk and
# is never half done. Removed when the app is healthy again.
STOPPING="$BACKUP_DIR/UPDATE-STOPPING.txt"   # the old version is being stopped, nothing can have been changed
STARTED="$BACKUP_DIR/UPDATE-STARTED.txt"     # the new version may have started and changed the database
UNDOING="$BACKUP_DIR/UPDATE-UNDOING.txt"     # the new version is stopped; image and database are being put back
UNDONE="$BACKUP_DIR/UPDATE-UNDONE.txt"       # image and database are the old ones again, only the start is left
UNDO_FAILED="$BACKUP_DIR/UNDO-FAILED.txt"    # someone has to undo it by hand; until then nothing is started or updated
FAILED_IMAGE="$BACKUP_DIR/FAILED-IMAGE.txt"  # the version that didn't get healthy: not installed again
marker=""
backup=""                    # the database backup of this update
old="" new=""                # the images before and after (ids); old empty: no update that could be undone
was_running=""

write_marker() {
    printf '%s\n' "An update of Brick Tidy began on $(date '+%Y-%m-%d %H:%M:%S'). nas-update.sh reads this file and removes it at the end." \
        "To undo the update by hand: docs/deploy-nas.md, \"Rolling back by hand\"." \
        "backup=$backup" "old=$old" "new=$new" "was_running=$was_running" > "$BACKUP_DIR/.marker" \
        && mv -f "$BACKUP_DIR/.marker" "$STOPPING" && sync && marker=$STOPPING
}
read_marker() {
    marker=$1
    backup=$(sed -n 's/^backup=//p' "$marker")
    old=$(sed -n 's/^old=//p' "$marker")
    new=$(sed -n 's/^new=//p' "$marker")
    was_running=$(sed -n 's/^was_running=//p' "$marker")
}
next_step() { mv -f "$marker" "$1" && sync && marker=$1; }
forget_failed_image() {
    rm -f "$FAILED_IMAGE"
    # The name it was kept under, if it was; the image itself goes with it
    docker rmi "$(tagged "$image" broken)" >/dev/null 2>&1 || true
}
update_is_over() {
    [ -n "$marker" ] || return 0
    rm -f "$marker" && sync
    marker=""
}
by_hand() {
    echo "The backup from just before the update: ${backup:-none, there was no database}. The image from before: $old. Put them back by hand, then delete $UNDO_FAILED (docs/deploy-nas.md, \"Rolling back by hand\")"
}

# Ends a run that has changed nothing; the app is started again if this run (or
# the one that was cut off) stopped it
not_updating() {
    local note="the app runs as before"
    if [ "$was_running" = yes ]; then
        docker start "$cid" >>"$LOG_FILE" 2>&1
        wait_healthy || note="THE APP ISN'T HEALTHY (status: ${status:-unknown})"
    elif [ "$was_running" = no ]; then
        note="the app was stopped before and still is"
    fi
    update_is_over
    fail "$1, not updating; $note (reasons in $LOG_FILE)"
}

# The update can't be undone. The app stays stopped: an older version on a
# database that a newer one may have changed could do more harm
give_up() {
    local state="The database may not be as it was before the update, and the app is stopped"
    compose stop "$SERVICE" >>"$LOG_FILE" 2>&1
    ! is_running "$(container)" || state="THE NEW VERSION STILL RUNS and may change the database: stop it"
    # Once it is repaired by hand, the next night must not install the same version again
    [ -z "$new" ] || echo "$new" > "$FAILED_IMAGE"
    next_step "$UNDO_FAILED"
    fail "$1. THE ROLLBACK FAILED TOO. $state. $(by_hand). Reasons in $LOG_FILE"
}

# The last step of a rollback: the old version starts. It fails in any case, so
# that the Task Scheduler's mail tells
start_old_version() {
    local again=""
    status="docker compose can't start it"
    if compose up -d --force-recreate "$SERVICE" >>"$LOG_FILE" 2>&1 && wait_healthy; then
        # The old version works, so it was the new one: don't install that one again
        if [ -n "$new" ]; then
            echo "$new" > "$FAILED_IMAGE"
            again=". The new version isn't installed again until another one is published (--force tries it again)"
        fi
        update_is_over
        fail "$1; rolled back to the previous version, which is healthy (see $LOG_FILE)$again"
    fi
    save_logs
    update_is_over
    fail "$1; rolled back to the previous version, but it isn't healthy either (status: ${status:-unknown}); last logs in $LOG_FILE, database backup: $backup"
}

# A version that doesn't get healthy is undone at once: the previous image comes
# back, and the database from just before the update (the new version may have
# changed it)
roll_back() {
    local undone
    log "$1: rolling back"
    # Nothing may write to the database while it is put back
    compose stop "$SERVICE" >>"$LOG_FILE" 2>&1
    cid=$(container) || give_up "$1; the new version can't be looked up"
    ! is_running "$cid" || give_up "$1; the new version can't be stopped"
    docker tag "$old" "$image" 2>>"$LOG_FILE" || give_up "$1; the old image can't be put back as $image"
    log "$image is the previous image again"
    if [ -n "$backup" ]; then
        # What the new version left, in case someone has used it
        undone="$BACKUP_DIR/undone-$(date '+%Y%m%d-%H%M%S').sqlite.gz"
        cid=""    # with the previous image, which has its name back
        if make_backup "$undone" && [ -z "$backup_empty" ]; then
            sync
            log "The database as the new version left it: $undone"
        else
            log "The database as the new version left it couldn't be copied (reason in $LOG_FILE)"
        fi
    fi
    [ "$marker" = "$UNDOING" ] || next_step "$UNDOING" || give_up "$1; $marker can't be renamed"
    if [ -n "$backup" ]; then
        restore_sqlite "$backup" >>"$LOG_FILE" 2>&1 || give_up "$1; the database can't be restored"
        log "Database restored from $backup"
    fi
    # From here on the family may write to the old database again: it must not be restored a second time
    next_step "$UNDONE" || give_up "$1; $marker can't be renamed"
    start_old_version "$1"
}

# Finishes an update that was cut off (a power cut, a kill). Before any pull: the
# image's name must still be that of the update, and a newer version must not take
# a database that a broken one may have changed
finish_cut_off_update() {
    local why="An update was cut off, and the new version isn't healthy"
    if [ -e "$STOPPING" ]; then
        read_marker "$STOPPING"
        log "An update was cut off before the new version started, so nothing was changed"
        if [ "$was_running" = yes ] && [ -n "$cid" ]; then
            docker start "$cid" >>"$LOG_FILE" 2>&1
            wait_healthy || log "THE APP ISN'T HEALTHY (status: ${status:-unknown})"
        fi
        update_is_over
        return 0
    fi
    if [ -e "$UNDONE" ]; then
        read_marker "$UNDONE"
        start_old_version "An update was cut off while it was being undone"
    elif [ -e "$UNDOING" ]; then
        # Whatever runs now, also if someone started it by hand: its database may not be put back yet
        read_marker "$UNDOING"
        why="An update was cut off while it was being undone"
    else
        read_marker "$STARTED"
        log "An update was cut off while the new version was being started: starting it and waiting for it"
        # By the compose file only if its name still stands for that version
        if [ "$(image_id "$image")" = "$new" ]; then
            compose up -d "$SERVICE" >>"$LOG_FILE" 2>&1
        else
            docker start "$cid" >>"$LOG_FILE" 2>&1
        fi
        if wait_healthy; then
            find_container
            if [ "$(image_of "$cid")" = "$old" ]; then
                log "The version from before runs and is healthy: nothing to undo"
            else
                log "The new version is healthy: the update had succeeded"
                forget_failed_image
            fi
            update_is_over
            return 0
        fi
        save_logs
    fi
    image_id "$old" >/dev/null || give_up "$why; the image from before is gone"
    if [ -n "$backup" ]; then
        backup_is_good "$backup" 2>>"$LOG_FILE" || give_up "$why; its backup is gone or damaged"
    fi
    roll_back "$why"
}

# Keep the backup and delete a backup only if it is beyond the newest $BACKUP_KEEP
# and older than $BACKUP_MIN_DAYS days
keep_backup() {
    log "Database backup: $backup"
    # shellcheck disable=SC2012  # names of this script's own, sorted by age
    ls -1t "$BACKUP_DIR"/brick-tidy-*.gz 2>/dev/null | tail -n +$((BACKUP_KEEP + 1)) | while read -r file; do
        if [ -n "$(find "$file" -mmin +$((BACKUP_MIN_DAYS * 24 * 60)))" ]; then
            rm -f "$file" && log "Removed old backup $(basename "$file")"
        fi
    done
    # What rollbacks have thrown away
    find "$BACKUP_DIR" -name 'undone-*.gz' -mmin +$((BACKUP_MIN_DAYS * 24 * 60)) -exec rm -f {} \;
}

install_update() {
    local target
    target="$BACKUP_DIR/brick-tidy-$(date '+%Y%m%d-%H%M%S').sqlite.gz"
    if [ -n "$old" ]; then
        # Stopped before the backup, so nothing is written between it and the new version:
        # a rollback would lose that
        backup=""
        write_marker || not_updating "cannot write to $BACKUP_DIR (disk full?)"
        log "Stopping the app; don't switch anything off now"
        docker stop "$cid" >>"$LOG_FILE" 2>&1 || not_updating "the app can't be stopped"
    fi
    make_backup "$target" || not_updating "database backup failed"
    if [ -n "$backup_empty" ]; then
        log "No database to back up yet"
    else
        backup=$target
        keep_backup
    fi
    if [ -n "$old" ]; then
        # Written again, now with the backup's name
        if ! write_marker || ! next_step "$STARTED"; then
            not_updating "cannot write to $BACKUP_DIR (disk full?)"
        fi
    fi
    if ! compose up -d "$SERVICE" >>"$LOG_FILE" 2>&1; then
        [ -n "$old" ] || fail "docker compose up failed"
        # Not necessarily the new version's fault (a port, the compose file): it may be tried again
        new=""
        roll_back "docker compose up failed"
    fi
    if ! wait_healthy; then
        save_logs
        [ -n "$old" ] || fail "app not healthy after ${HEALTH_TIMEOUT}s (status: ${status:-unknown}); last logs in $LOG_FILE, backup in $BACKUP_DIR"
        roll_back "app not healthy after ${HEALTH_TIMEOUT}s (status: ${status:-unknown})"
    fi
    update_is_over
    forget_failed_image
}

# Runs one of the two functions above so that Ctrl-C, a closed terminal or a
# "stop" can't end it half way, with the app down: in a process group of its own
# ("set -m"), as Ctrl-C goes to a terminal's whole group, with it to every docker
# command, and those don't ignore it
protected() {
    trap '' HUP INT TERM
    set -m
    { ln -sfn "$BASHPID" "$LOCK"; "$@"; } </dev/null &
    set +m
    wait $! || exit 1
    ln -sfn $$ "$LOCK"
    trap - HUP INT TERM
}

# --- the run -----------------------------------------------------------------------------------------------------------

log "Checking for updates in $APP_DIR (project: ${COMPOSE_PROJECT_NAME:-default})"
if [ -e "$UNDO_FAILED" ]; then
    read_marker "$UNDO_FAILED"
    fail "an earlier update couldn't be undone, so nothing is updated. $(by_hand)"
fi
compose config >/dev/null 2>>"$LOG_FILE" \
    || fail "there is a mistake in $APP_DIR/$compose_file or .env, not updating (reason in $LOG_FILE)"
image=$(wanted_image)
[ -n "$image" ] || fail "$APP_DIR/$compose_file names no image for $SERVICE, not updating"
find_container
if [ -e "$STOPPING" ] || [ -e "$STARTED" ] || [ -e "$UNDOING" ] || [ -e "$UNDONE" ]; then
    protected finish_cut_off_update
    find_container
fi
marker="" backup="" old="" new="" was_running=""

compose pull --quiet "$SERVICE" >>"$LOG_FILE" 2>&1 || fail "docker pull failed (network or registry login?)"
wanted=$(image_id "$image") || fail "there is no image $image after the pull, not updating"
running=""
[ -z "$cid" ] || running=$(image_of "$cid")

# A version that was rolled back before isn't installed again, until another one is published
if [ "$FORCE" -eq 0 ] && [ -n "$running" ] && [ "$running" != "$wanted" ] \
    && [ "$wanted" = "$(cat "$FAILED_IMAGE" 2>/dev/null)" ]; then
    log "The published $image failed here before, so it isn't installed again until another one is published (--force tries it again)"
    # The name stands for the running version again, so that a "docker-compose up" doesn't start the broken one
    docker tag "$wanted" "$(tagged "$image" broken)" 2>>"$LOG_FILE" && docker tag "$running" "$image" 2>>"$LOG_FILE"
    wanted=$running
fi

if [ -n "$cid" ] && [ "$running" = "$wanted" ] && [ "$FORCE" -eq 0 ]; then
    # Nothing to install, but report a broken app (e.g. crash-looping after a
    # change to .env) instead of calling it up to date
    if ! wait_healthy; then
        save_logs
        fail "up to date, but the app is not healthy (status: ${status:-unknown}); last logs in $LOG_FILE"
    fi
    log "Up to date"
    exit 0
fi
if [ "$running" != "$wanted" ]; then
    log "Updating to the new image"
else
    log "Recreating the container (forced)"
fi

# Keep the running image as :previous, so pruning can't remove it and a rollback
# stays possible (see "Rolling back by hand" in docs/deploy-nas.md). Named after the image
# in the compose file: that name leads back to it
if [ -n "$cid" ] && [ "$running" != "$wanted" ]; then
    case "$image" in
        *@*|*:previous) fail "$image in $compose_file couldn't be undone if it is broken (name the image with a tag like :latest), not updating" ;;
    esac
    previous=$(tagged "$image" previous)
    docker tag "$running" "$previous" 2>>"$LOG_FILE" || fail "the current image can't be kept, not updating"
    log "Kept current image as $previous"
    old=$running new=$wanted
    case "$(docker inspect -f '{{.State.Status}}' "$cid")" in
        running|restarting) was_running=yes ;;
        *) was_running=no ;;
    esac
fi

protected install_update

# Remove superseded (dangling) images to save disk space
docker image prune -f >/dev/null 2>&1

log "Update complete, app healthy"

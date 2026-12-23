# Deploying Brick Tidy on a Synology NAS

The NAS runs the image that CI publishes to the GitHub Container Registry,
`ghcr.io/frankandreas/brick-tidy:latest`, whenever a change lands on `main` and the tests pass.
The repository is public, so no registry login is needed.

Everything worth keeping lives in one folder, `data/`: the SQLite database (catalog, projects,
detections), the photos and the downloaded Rebrickable CSVs.

## Prerequisites
- A Synology NAS with **Container Manager** installed.
- SSH access to the NAS (**Control Panel → Terminal & SNMP → Enable SSH**).

## Installation

1. **Create a user for the app** (recommended). In DSM, **Control Panel → User & Group → Create** a
   user such as `bricktidy`, with a random password and no application permissions. On the shared
   folder that holds the app folder (e.g. `docker`), give it **Read only** (or no access): the nightly
   update runs as root, so the app's user must not be able to change `compose.yaml` or
   `nas-update.sh`. It still writes `data/`, because it owns it. Look up its IDs over SSH:
   ```bash
   id bricktidy    # e.g. uid=1032(bricktidy) gid=100(users)
   ```
   Skip this step to run as the image's built-in user instead (1000:1000).
2. **Prepare the folder.** Create the app folder (e.g. `/volume1/docker/brick-tidy`), upload
   `docker-compose.nas.yml` into it **renamed to `compose.yaml`**, and change the port in it if 8080
   is taken. Then create the data folder, owned by the app's user:
   ```bash
   cd /volume1/docker/brick-tidy
   sudo mkdir -p data
   sudo chown -R 1032:100 data    # the IDs from step 1, or 1000:1000
   ```
3. **Create `.env`** with the user's IDs and, optionally, the API keys (see `.env.example`):
   ```bash
   printf 'PUID=1032\nPGID=100\n' | sudo tee .env    # IDs from step 1
   sudo chmod 600 .env
   ```
   Add `INFOMANIAK_AI_TOKEN=...` and `INFOMANIAK_AI_PRODUCT_ID=...` (Infomaniak AI fallback for set
   and brick recognition), or `ANTHROPIC_API_KEY=...` for Claude instead (see
   [AI fallback](../README.md#ai-fallback)), and `REBRICKABLE_API_KEY=...` (better part-ID mapping)
   if you have them. Keep `.env` private.
4. **Import the Rebrickable catalog** (about a minute on a NAS; the database grows to ~160 MB):
   ```bash
   sudo docker-compose run --rm brick-tidy python /app/scripts/import_rebrickable.py --download
   ```
5. **Start** with `sudo docker-compose up -d`, or create a Container Manager **Project** on this folder
   ("Create project with existing docker-compose.yml").
6. Open `http://<NAS_IP>:8080` on the phone.

Re-run step 4 now and then to pick up new sets; it replaces the catalog and keeps your projects.
The command in step 4 is the Python image's; with the [Go backend](#trying-the-go-backend) it is
`sudo docker-compose run --rm brick-tidy import-catalog --download`.

## Updates
Set up [automatic updates](#automatic-updates) to install new versions nightly, or update by hand:

```bash
sudo docker-compose pull
sudo docker-compose up -d
```

## Automatic updates

`scripts/nas-update.sh` checks for a new image and installs it. Run nightly by DSM's Task Scheduler, it:

1. pulls the image; if neither a newer one was published nor the compose file names another one, it
   only checks that the app is healthy and stops,
2. keeps the running image tagged as `:previous` and stops the app,
3. backs up the database to `db-backups/` (a checked copy; it keeps at least the newest 5 and
   everything from the last 7 days; the app migrates the database when it starts),
4. starts the new version and waits until it is healthy,
5. if it doesn't get healthy within 5 minutes, puts the previous image and the database from step 3
   back and fails, so that you get the mail. That version isn't installed again; the next one
   published is. (If Docker can't start the new container at all, the cause may be the NAS, e.g. a
   port in use, so that is tried again every night, with a mail each time.)

All of it is logged to `logs/update.log`. The app is down while the backup and the start run (a
minute or so on a NAS). An update that was cut off (a power cut, a stopped task) is finished or
undone by the next run.

It finds the compose file by its usual names (`compose.yaml`, `docker-compose.yml`, ...), updates
only the service `brick-tidy` in it and never changes it or `.env`. It also removes dangling
(untagged) Docker images to save space, including those of other projects on the NAS. Photos are not
touched by updates and are not in these backups; include `data/` in your regular NAS backup (e.g.
Hyper Backup).

### Setup
1. Copy `scripts/nas-update.sh` into the app folder (next to the compose file) and make it executable:
   ```bash
   sudo chmod +x /volume1/docker/brick-tidy/nas-update.sh
   ```
2. Run it once by hand and check that it ends with "Up to date" or "Update complete":
   ```bash
   sudo /volume1/docker/brick-tidy/nas-update.sh
   ```
3. In DSM, open **Control Panel → Task Scheduler → Create → Scheduled Task → User-defined script**:
   - **General**: any name (e.g. `Brick Tidy update`), user **root**
   - **Schedule**: daily, at a quiet time (e.g. 03:45)
   - **Task Settings**: tick **Send run details by email** and **only when the script terminates
     abnormally**, and enter the command:
     ```bash
     bash /volume1/docker/brick-tidy/nas-update.sh
     ```

### Rolling back an update
A version that doesn't get healthy is rolled back by the script itself. To try it again before
another one is published (e.g. after fixing `.env`), run the script once with `--force`.

The database as the failed version left it is kept as `db-backups/undone-*.sqlite.gz`, in case
someone had used it; nothing reads these files, and they are removed after 7 days.

### Rolling back by hand
If a new version is healthy but misbehaves, or the mail says *THE ROLLBACK FAILED TOO*, go back to
the previous one by hand. First **disable the scheduled task**, otherwise a later night may install a
new version over your repair. Then, in the app folder:

```bash
cd /volume1/docker/brick-tidy
# 1. Point latest at the previous image (with the Go backend the name is .../brick-tidy/backend-go;
#    after a failed rollback, the mail and logs/update.log name the backup and the image)
sudo docker tag ghcr.io/frankandreas/brick-tidy:previous ghcr.io/frankandreas/brick-tidy:latest
# 2. Restore the database from the backup taken right before the update
#    (the new version may have migrated it). Changes made since the update are lost.
sudo docker stop brick-tidy
#    The backup is unpacked next to the database and replaces it only if it is whole: after an
#    error from gunzip the database is as it was; take an older backup then. Files that a killed
#    container left beside the database go too: SQLite would apply them to the restored one.
sudo sh -c 'cp -p data/brick_tidy.sqlite3 data/restored.db &&
    gunzip -c db-backups/brick-tidy-YYYYMMDD-HHMMSS.sqlite.gz > data/restored.db &&
    rm -f data/brick_tidy.sqlite3-journal data/brick_tidy.sqlite3-wal data/brick_tidy.sqlite3-shm &&
    mv data/restored.db data/brick_tidy.sqlite3'
# 3. Start the previous version
sudo docker-compose up -d
# 4. Only after THE ROLLBACK FAILED TOO: the script does nothing while this file is there
sudo rm -f db-backups/UNDO-FAILED.txt
```

Re-enable the task once a fixed version is published.

## Trying the Go backend

There is a second image with the same app written in Go, which needs much less memory:
`ghcr.io/frankandreas/brick-tidy/backend-go:latest`. It uses the same `data/` folder, database,
`.env` and page as the Python one, so you can switch in both directions and keep everything.

**Before the switch**
- The package `brick-tidy/backend-go` must be public on GitHub, like the Python one. Until then the
  script ends with "docker pull failed" and changes nothing.
- Put the current `scripts/nas-update.sh` into the app folder (`scripts/deploy-nas.sh` does that). An
  older one doesn't notice a changed image name.
- Run it once and see it end with "Up to date" or "Update complete".
- Have your regular backup of `data/` up to date.

**Switch**
1. In the app folder's `compose.yaml`, change this one line:
   ```yaml
       image: ghcr.io/frankandreas/brick-tidy:latest
   ```
   to
   ```yaml
       image: ghcr.io/frankandreas/brick-tidy/backend-go:latest
   ```
   Behind the family hub's gate it is the same line, under the service `brick-tidy`.
2. Run the script, **not** `sudo docker-compose up`, which would switch without a backup and without
   a way back:
   ```bash
   sudo /volume1/docker/brick-tidy/nas-update.sh
   ```
   It ends with "Update complete". If the Go version doesn't start, the Python one and its database
   come back by themselves.

**Check**
- [ ] The app opens at home, and through the hub if you use its gate.
- [ ] Start a project.
- [ ] Upload a photo and see the bricks recognized.
- [ ] Find a brick in a photo of loose bricks.
- [ ] Memory: `sudo docker stats --no-stream brick-tidy`, at rest and after some uploads.
- [ ] The next morning, `logs/update.log` ends with "Up to date".

The catalog import is a command of the program now:

```bash
# Go
sudo docker-compose run --rm brick-tidy import-catalog --download
# Python
sudo docker-compose run --rm brick-tidy python /app/scripts/import_rebrickable.py --download
```

**Way back:** change the line back to `ghcr.io/frankandreas/brick-tidy:latest` and run the script
again. It works the same way, also when the Go app no longer starts, and what you entered with Go
stays.

### Deploying from your computer
To install the latest version right away, or to roll out a new version of `nas-update.sh`, run from
a checkout of this repository:

```bash
cp .deploy.env.example .deploy.env   # once; then set NAS_HOST and NAS_DIR in it
scripts/deploy-nas.sh
```

It shows how the NAS's `nas-update.sh` differs from the repository's, uploads it after you confirm,
and runs the update. Add `--force` to restart the app even without a new version, e.g. after editing
`.env` or the compose file on the NAS. The compose file and `.env` belong to your deployment and are
never copied.

- Connect once by hand (`ssh user@<NAS_IP>`) to verify and accept the NAS's host key; the script
  never accepts unknown keys.
- **Password:** without further setup, ssh and sudo ask for it. To avoid typing it, set
  `NAS_PASS_CMD` in `.deploy.env` to a command that prints it, e.g. `NAS_PASS_CMD=pass show nas`. The
  password is piped straight to ssh and `sudo` and never stored, shown or logged.
- `.deploy.env` is gitignored, so your NAS address stays out of the repository.

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `PermissionError` / *unable to open database file* in `sudo docker-compose logs` | `data/` doesn't belong to `PUID:PGID` | `sudo chown -R <PUID>:<PGID> data` |
| The app says the catalog is missing | The import (step 4) hasn't run, or ran with another compose file | Run step 4 in the app folder |
| Email from Task Scheduler: *up to date, but the app is not healthy* | The app keeps crashing without an update, e.g. after a change to `.env` | Check `logs/update.log`, fix the cause, then `sudo docker-compose up -d` |
| Email from Task Scheduler: *app not healthy … rolling back* | A new version fails to start; the previous one is running again | Check `logs/update.log` (it has the app's log). Nothing else to do: the next version published is installed |
| Email from Task Scheduler: *THE ROLLBACK FAILED TOO* or *an earlier update couldn't be undone* | The previous version or its database couldn't be put back (e.g. a full disk) | [Roll back by hand](#rolling-back-by-hand) |
| *Another update is running*, but none is | — | The script takes over a lock left by a cut-off run; if not, remove `.update.lock` in the app folder |
| Uploads are slow | Brick recognition is network-bound (Brickognize), not CPU-bound | Usually fine on a NAS; detection itself takes ~0.5 s per photo |

# Brick Tidy's backend in Go: design

Date: 2026-12-22 · Status: approved (2026-12-22) · Size: **small, with a risky picture part** (go-migration skill)

## Why

The NAS has 1.75 GB RAM and swaps. Brick Tidy's Python image, measured on a laptop on 2026-12-22 with invented data
(12 MP photos of 8 bricks, AI off, Brickognize unreachable):

| | Python |
|---|---|
| At rest (`docker stats`) | 122 MiB |
| 30 s after 5 uploads (`docker stats`) | 268 MiB |
| Peak (cgroup `memory.peak`, includes file cache) | 747 MiB |
| One upload | 0.8–0.9 s |

## Goals

- A **drop-in** Go backend in `backend-go/`: same API, database file and schema, files on disk, frontend and environment
  variables.
- It finds the same bricks and measures the same colours as Python.
- Memory, measured the same way: at most **40 MiB** at rest, **80 MiB** 30 s after the uploads, **300 MiB** peak. An
  upload takes no longer than in Python. These are targets, not measurements; task 1 checks them before the rest is
  ported.
- The NAS can switch Python ↔ Go with `scripts/nas-update.sh`, and either one can use what the other wrote.

## Non-goals

- New features, API cleanups or better brick detection. The backend is frozen from this design until the NAS switch.
- Porting `backend/tools/compare_ai.py` and its 3 tests. It stays with Python and goes when Python goes.
- Deleting Python. That is a later PR, after the NAS has run Go and Andreas says so.

## Anti-goals (a failure even if it runs)

- Detection or colours that drift from Python's.
- Data Python can't read any more.
- Tokens, keys or the Infomaniak product ID in an error message or a log line.
- Any use of real data: tests use invented photos and the CSV fixtures only.

## Approaches

1. **Go with a small C++ bridge to OpenCV** (*Andreas's choice*). Same algorithms, so the same results. Costs a C++
   build step.
2. Rewriting the picture steps in pure Go: the smallest image, but edges, outlines and colour conversion written by hand
   could shift the results.
3. GoCV: less code of our own, but it brings in far more of OpenCV than needed.

**Changed since the choice** (*my call*): OpenCV is built from source instead of taken from Debian. Debian's package pulls
in graphics drivers and LLVM, most of its 235 MB. Python's wheel is OpenCV 5.1.0, and that release can be built with only
`core`, `imgproc`, `imgcodecs` and what they depend on (`geometry`, `flann`), linked statically. Photos are then also read
and written by the same code as today, so no separate reader is needed. The price is a longer first build; CI and the dev
image keep it as a cached layer. If that build fails, the fallback is Debian's `imgproc` with libjpeg, libpng and libwebp.

## How

### Stack

- Plain `net/http`, `database/sql` with `mattn/go-sqlite3`, `slog`. No Huma or sqlc, unlike the earlier apps: the
  frontend is plain JavaScript and uses no generated API types, and there are few queries. FastAPI's `/docs` and
  `/openapi.json` (and `/redoc`) go; the frontend doesn't use them.
- One program with these commands: `serve`, `healthcheck`, `import-catalog [--download] [--dir]`, `backup <path|->`,
  `restore <path|->`.
- Trial image `ghcr.io/frankandreas/brick-tidy/backend-go`; `ghcr.io/frankandreas/brick-tidy` stays Python until the
  cleanup. The Go image carries the frontend too, as today, and runs as 1000:1000 or `PUID:PGID`.
- The healthcheck, `GOMEMLIMIT` and `MALLOC_ARENA_MAX=2` are set in the image. Brick Tidy's compose files define no
  healthcheck, so switching means changing only the `image` line.

### Pictures

- The bridge has a few whole operations (detect and write the crops, measure a colour, prepare a photo for the AI,
  compare two colours), not one function per OpenCV call. C++ exceptions never cross into Go; they become errors.
- numpy's steps (percentile, median, the least-squares surface fit) and Python's rounding of halves to even are copied,
  including the constants in `detector.py` and `colors.py`.
- **One picture is processed at a time**; others wait. Python measures four crops at once. Brickognize and the AI are
  still asked for up to four crops at once, outside that slot.
- Uploads are streamed to disk instead of read into memory. Memory is given back after the last upload (brightville's
  `memtrim`).

### API

- The same routes, status codes, JSON fields and `null`s, and the same `detail` texts, because the page shows them.
- The page's files keep `Cache-Control: no-cache` with an ETag; photos and crops keep the default caching. Range requests
  and 304 work. Folders are never listed, and nothing outside `photos/`, `crops/` and the frontend is reachable.
- `X-Hub-Theme` on `/api/viewer` works as today, for the hub's gate.

### Outgoing requests

- Brickognize, Rebrickable, Infomaniak and Claude get the same requests as today: fields, prompts, schemas, the cached
  parts list, one retry for a wrong Infomaniak answer, and falling back when it refuses `response_format`.
- Claude is called over plain HTTP, with the two retries and the error texts the Python SDK gives today. The builder checks
  the request against Anthropic's current documentation.
- Redirects are not followed, except for the catalog download, as today.

### Database

- The same `CREATE … IF NOT EXISTS` script and the `detections.color` migration. The file has no version number, so there
  is no version check; `restore` refuses a file that isn't a Brick Tidy database or is damaged.
- Foreign keys on, journal mode unchanged. Nothing slow happens inside a transaction. The parts lookup at Rebrickable
  runs outside one.
- Times come from SQLite's `datetime('now')`, as today. No logic depends on "today", so there is no time zone to decide.
- JSON columns hold the same values as Python's; spaces and escapes may differ, since both sides parse them.

### The switch

- `scripts/nas-update.sh` backs up and restores through whichever backend is running, and puts the old image and database
  back when a new version doesn't get healthy. Today it only reports that. Adapted from brightville's `7d6810a`, with
  its test, keeping this repo's recent fixes (cut-off backups, stale locks).
- `docs/deploy-nas.md` gets "Trying the Go backend", including the new import command:
  `sudo docker-compose run --rm brick-tidy import-catalog --download`.

## Deliberate differences

1. Numbers in JSON must be numbers: Pydantic also takes `"5"`. The page sends real numbers; the builder confirms this.
2. 422 answers for malformed input have the same status, but their `detail` is worded differently.
3. The technical part of "Brickognize request failed: …" is Go's wording, not httpx's.
4. Claude's time limit of 10 minutes covers a whole attempt; Python counts each read. The other services keep Python's
   limits, which only count while nothing moves.
5. The program reads environment variables only, not a `.env` file itself. Compose passes `.env` as today, and a dev script
   does so for local use. An empty variable means the default.
6. Only real JPEG, PNG and WebP files are read. Python goes by the ending but reads by content, so a GIF, TIFF or AVIF
   named `.jpg` works there; Go answers 415, as for any unreadable picture.
7. A Brickognize item with a missing or `null` score counts as 0; Python answers `null` with a 500.
8. A crop that can't be written (a full disk) fails the upload; Python ignores it and stores a crop that isn't there.
9. A catalog colour that isn't six hex digits counts as no colour (no distance); Python answers with a 500.
10. A photo of only 1 or 2 pixels is refused with a 415 where bricks are looked for; Python reads it.
11. Variable names must be in upper case, as in `.env.example`; Python takes any case.
12. A catalog CSV with a word where a number belongs gives a 500 when that row is read; Python passes the word on for sets.
    A `.csv.gz` with anything after its data is refused.
13. Files: a malformed `Range` is a 416 (Python: 400), several ranges at once are laid out differently, a path that leaves the
    folder and comes back (`photos/../photos/…`) is a 404, a range past the end is a 416 with a text, and symlinks with an absolute target aren't followed.
14. A JSON body over 1 MiB gets a 413; Python has no limit.
15. Odd JSON: `NaN` or `1e400` gets a 422, and half of a surrogate pair in a name is stored as `U+FFFD`; Python answers most
    of these with a 500. A body that isn't UTF-8 gets a 400 from both, one that begins as UTF-16 a 422 from Python.
16. JSON answers write `<`, `>` and `&` as `\u003c` and so on, and a score of 1.0 as `1`. The values are the same.
17. Outside services: redirects are not followed at all (Python's Claude SDK does), and of its environment variables only
    `ANTHROPIC_BASE_URL` counts. An answer from Brickognize, Rebrickable or Claude in an odd shape becomes an error on the
    brick, no alias, or a 500, where Python gives a 500 or a 415.
18. When Infomaniak refuses `response_format` while several bricks are asked about at once, each retries without it; in Python
    some of them could fail.
19. An upload is written to `photos/.upload-…` first and renamed when it is complete; leftovers go at the next start.
20. Broken upload forms that no browser sends: a part without a name is ignored and bare line feeds are accepted (Python:
    400 for both), and a body that ends within a part's header is a 400 (Python uses the parts before it). Over 1000 files
    are refused as "Too many fields". `NaN` in an AI's answer gives another error text.
21. `import-catalog` reports a failure in one line; Python prints a traceback. The exit status is the same.

More found during the port are added here.

## Python bugs found, not fixed in the port

Each gets its own PR after the port:

- Deleting a project leaves its photos and crops on disk.
- The find-bricks page shows a photo's time in UTC.
- A catalog download that breaks off leaves a damaged file under its final name.

## Tests

- Every Python test except `test_compare_ai.py` gets a Go test of the same name and assertions; a parity check in CI
  enforces it.
- **Picture comparison:** the same invented photos go through both backends (plain, noisy and wood-like surfaces, uneven
  light, EXIF rotation, PNG and WebP, a close-up, an empty surface). The number and order of bricks must match, boxes may
  differ by 2 px, and each colour channel by 3 of 255. Anything beyond that is explained here or fixed.
- **Contract check:** one scripted session against both backends with fake outside services, comparing values and
  refusals. Then each backend opens the other's database and files.
- Memory and upload time, measured as in the table above.
- `nas-update.sh`: updating, switching both ways, rolling back.

## Tasks

1. OpenCV build and picture code, compared with Python and measured. **Stop and report to Andreas if results drift or
   the memory targets are missed.** → review
2. Server skeleton, configuration, database, catalog import, backup and restore, Dockerfile, CI. → review
3. Sets, projects, parts and the viewer; the frontend's files.
4. Outside services, photo upload, detections and set identification. → review
5. Proof against Python.
6. The switch files, then a review of the whole branch and the PR.

## After this PR

- **Switch:** Andreas makes the package public and changes the NAS's `image` line. family-hub's
  `deploy/brick-tidy/compose.yaml` names the image too. It keeps the plain name, which becomes Go at the cleanup, so it
  only needs a PR if it should follow the trial.
- **Cleanup**, on Andreas's word: Python is deleted, `backend-go/` becomes `backend/`, and both image names are published
  until the NAS uses the plain one again.

## Left to the builder

The package layout, the bridge's exact functions, and the dev image. Go runs in Docker only; nothing is installed on the
laptop, and no image is built with less than 3 GB free on `/home`.

## Andreas's alone

Approving this design and the plan, merging, package visibility, and everything on the NAS.

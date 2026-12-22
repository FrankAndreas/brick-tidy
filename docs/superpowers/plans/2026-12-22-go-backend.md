# Brick Tidy Go Backend Implementation Plan

> **For agentic workers:** the go-migration skill's process applies: `go-porter` implements a task from a brief file,
> `migration-reviewer` reviews tasks 1, 2, 4 and the whole branch, `migration-verifier` does task 5. Steps use checkbox
> (`- [ ]`) syntax for tracking.

**Goal:** A Go backend in `backend-go/` that replaces the Python one without anyone noticing, except in memory use.

**Architecture:** One Go program serves the API, the frontend and the media files, and has the import, backup and restore
commands. A small C++ bridge (cgo) runs the picture steps on a statically linked OpenCV 5.1.0, the version Python uses.
Python stays untouched and is the reference.

**Tech Stack:** Go 1.27.5 on Debian trixie, `net/http`, `database/sql` with `mattn/go-sqlite3`, `slog`, OpenCV 5.1.0.

**Spec:** `docs/superpowers/specs/2026-12-22-go-backend-design.md`

## Global Constraints

- Python (`backend/app`) decides behaviour, except for the spec's "Deliberate differences". Don't change `backend/` or
  `frontend/`. New differences go into the report, and then into the spec.
- Invented data only. Never read `data/`, `.env`, `.deploy.env` or a real database.
- Nothing is installed on the laptop: Go runs through `scripts/go-dev.sh` (`GO_DIR=backend-go`), Python through the image
  `ghcr.io/frankandreas/brick-tidy:latest`. Stop if `/home` has less than 3 GB free. Never `docker prune`; remove only
  what you started, by name.
- No test or script calls Brickognize, Rebrickable, Infomaniak or Anthropic: only local fakes.
- No token, key or Infomaniak product ID in an error or a log line.
- Every Python test `test_foo_bar` becomes `TestFooBar` with the same assertions. No skipped tests, no build tags.
- Before each commit: `gofmt -l .` prints nothing; `go vet ./...` and `go test -race ./...` pass. Independent checks run at
  the same time; a measuring script aims to finish in about a minute.
- Stage files by path, never `git add -A`. Conventional Commits. No pushing.

## Review Focus

1. **A cut-off JPEG** (an upload over bad Wi-Fi): the same outcome as in Python, never a crash. → task 1
2. **The phone leaves during an upload**: once the file has arrived, recognition finishes and the photo is saved. → task 4
3. **Two people upload at once**: both get their result, no "database is locked". → task 4
4. **Brickognize answers oddly** (HTML with status 200, a numeric `id`, a `null` score): the brick still lands in the
   review. → task 4
5. **A broken CSV during the catalog import**: the old catalog and all projects stay as they were. → task 2

## Files

| Path | Responsibility |
|---|---|
| `backend-go/Dockerfile` | stages `opencv` (static build), `dev` (toolchain), `build`, runtime; context is the repo root |
| `backend-go/cmd/brick-tidy/` | the commands |
| `backend-go/cmd/visiondump/` | prints detections, colours and memory as JSON for the comparison; not in the image |
| `backend-go/internal/vision/` | the OpenCV bridge, the one-picture slot |
| `backend-go/internal/memtrim/` | from brightville |
| `backend-go/internal/config/` | environment variables |
| `backend-go/internal/db/` | open, schema, migration, backup, restore |
| `backend-go/internal/catalog/` | CSV import, sets, inventories, aliases, equivalents |
| `backend-go/internal/match/` | needed, present, missing |
| `backend-go/internal/ai/` | content blocks, schema check, Claude, Infomaniak |
| `backend-go/internal/recognize/` | Brickognize, Rebrickable, AI fallback, set identification |
| `backend-go/internal/api/` | routes, static files |
| `backend-go/internal/testimg/` | invented photos for tests (port of `tests/images.py`) |
| `scripts/` | `go-dev.sh`, `dev-go.sh`, `compare-vision.sh`, `test-parity.sh`, `contract-check.sh`, `measure-memory.sh`, `test-nas-update.sh` |

---

### Task 1: OpenCV and the picture code

**Files:** Create `backend-go/{go.mod,Dockerfile}`, `internal/{vision,memtrim,testimg}/`, `cmd/visiondump/`,
`scripts/{go-dev.sh,compare-vision.sh,compare_vision.py}`. Modify `.dockerignore` as needed.
**Reference:** `backend/app/services/{detector,colors,ai}.py`.

**Produces:**

```go
package vision

const MatchDistance = 20.0
var ErrUnreadable error // its message, wrapped: "Cannot read image <file name>"

type Box struct{ X, Y, W, H int }
type Crop struct {
	Path string
	BBox *Box // nil: the crop is the whole photo
}
func Detect(ctx context.Context, photoPath, cropsDir string) ([]Crop, error)
func MeasureColor(ctx context.Context, path string) (string, error) // "RRGGBB"; "" without a brick or a readable picture
func AIJPEG(ctx context.Context, path string) ([]byte, error)       // longest side 1568, quality 85, no metadata
func ColorDistance(measured, catalog string) float64
func MergeOverlapping(boxes []Box) []Box
```

`Detect`, `MeasureColor` and `AIJPEG` share one slot; waiting ends with the context's error.

- [ ] **Step 1: The `opencv` stage.** The 5.1.0 source tarball from GitHub, checked against a sha256 written in the
  Dockerfile. Static, Release, `BUILD_LIST=core,imgproc,imgcodecs`, `CPU_BASELINE=SSE3` with the default dispatch (as the
  wheel), IPP on, own JPEG, PNG, WebP and zlib, pkg-config file on; every other format, OpenCL, tests, apps and bindings
  off. Then `dev` on top of it, and `go-dev.sh` (from brightville) building `--target dev`.
  Check: a cgo test that prints `cv::getVersionString()` gives `5.1.0`.
  *If this can't be made to work, stop and report: the spec's fallback is Debian's `imgproc`.*
- [ ] **Step 2: Failing tests.** Port `test_detector.py` and `test_colors.py` (not
  `test_migration_adds_color_column…`, that is task 2). `testimg.MakePhoto(t, path, bricks, opts)` mirrors
  `make_photo`. Add:

```go
func TestCutOffJPEGBehavesAsInPython(t *testing.T) // half of a valid JPEG: no panic; result as the comparison shows
func TestOnlyJPEGPNGAndWebPAreRead(t *testing.T)   // a GIF named .jpg: errors.Is(err, ErrUnreadable)
func TestAIJPEGShrinksAndDropsMetadata(t *testing.T) // 4000x3000 with GPS -> 1568x1176, no "Exif" in the bytes
func TestWaitingForTheSlotEndsWithTheContext(t *testing.T) // slot filled directly, context already cancelled
```

- [ ] **Step 3: Implement the bridge.** Whole operations in C++, every exception turned into an error. The numpy steps:
  `percentile` interpolates linearly, `median` of an even count is the mean of the middle two, `lstsq` in double
  precision, `round()` rounds halves to even. Constants exactly as in Python.
- [ ] **Step 4: Tests pass**, also with `-race`.
- [ ] **Step 5: `compare-vision.sh`.** The Python image makes the photos of the spec's "Picture comparison" plus a cut-off
  JPEG (fixed seeds, up to 12 MP, at least 40 photos) and dumps detections and colours; `visiondump` does the same; the
  script compares. Pass: same number and order, boxes within 2 px, colour channels within 3. It also compares
  `ColorDistance` for 1000 random pairs: within 0.05.
- [ ] **Step 6: Measure.** `visiondump -measure` handles a 12 MP photo of 8 bricks 5 times (detect, then measure each
  crop) and prints peak memory, memory 30 s after `memtrim`, and time per photo. Try `cv::setNumThreads` 1 and the
  default; keep 1 unless an upload then takes longer than in Python.
- [ ] **Step 7: Commit** `feat: brick detection and colours in Go, on the same OpenCV as Python`.

**Gate:** if step 5 fails, or step 6 is over 300 MiB peak or 80 MiB afterwards, stop and report to Andreas. Then
`migration-reviewer`: memory safety of the bridge, rounding, constants.

### Task 2: Server skeleton, database, catalog, image

**Files:** Create `cmd/brick-tidy/`, `internal/{config,db,catalog,api}/`, `scripts/{dev-go.sh,test-parity.sh}`,
`backend-go/parity-exceptions.txt`; finish the Dockerfile. Modify `.github/workflows/ci.yml`, `.github/dependabot.yml`,
`.githooks/pre-commit`.
**Reference:** `config.py`, `db.py`, `inventory.py`, `scripts/import_rebrickable.py`.

**Produces:**

```go
package config
type Config struct {
	BrickognizeURL, BrickognizeSetsURL, RebrickableAPIKey string
	AIProvider, InfomaniakToken, InfomaniakProductID, AIModel, AnthropicKey, ClaudeModel string
	ConfidenceThreshold float64
	DataDir, FrontendDir string
}
func Load(getenv func(string) string) (Config, error) // an empty variable means the default

package db
func Open(path string) (*sql.DB, error) // one connection, foreign keys on, busy timeout 5 s, schema and migration
func Backup(ctx context.Context, path string, w io.Writer) error // writes nothing if there is no database
func Restore(ctx context.Context, path string, r io.Reader) error

package catalog
type Querier interface{ QueryContext(...); QueryRowContext(...) } // as database/sql declares them; *sql.DB and *sql.Tx fit
type Set struct{ SetNum, Name string; Year, ThemeID, NumParts *int64; ImgURL *string } // JSON names as the columns
type Item struct{ PartNum string; ColorID, Quantity int64 }
func ImportDirectory(ctx context.Context, d *sql.DB, dir string) (map[string]int, error)
func Download(ctx context.Context, client *http.Client, dir string) error
func NormalizeSetNum(s string) string
func Loaded(ctx context.Context, q Querier) (bool, error)
func GetSet(ctx context.Context, q Querier, setNum string) (*Set, error) // nil: unknown
func SearchSets(ctx context.Context, q Querier, query string) ([]Set, error)
func Inventory(ctx context.Context, q Querier, setNum string) ([]Item, error)
func Equivalents(ctx context.Context, q Querier, partNum string) ([]string, error)
func Aliases(ctx context.Context, q Querier, partNum string) ([]string, error)

package api
type Server struct{ /* config, database; tasks 3 and 4 add fields */ }
func (s *Server) Handler() http.Handler
```

- [ ] **Step 1: Failing tests.** Port `test_inventory.py` and `test_migration_adds_color_column_to_existing_database`. Add:

```go
func TestBrokenCSVKeepsTheOldCatalog(t *testing.T) // bad gzip in parts.csv.gz: error, old rows and projects unchanged
func TestSchemaIsPythons(t *testing.T)             // sqlite_master equals testdata/schema.sql, dumped from the Python image
func TestBackupOfADatabaseInUse(t *testing.T)      // during an open write: a whole file, quick_check ok
func TestBackupWithoutADatabaseWritesNothing(t *testing.T)
func TestRestoreRefusesOtherFiles(t *testing.T)    // text, a cut-off database, another app's database: target unchanged
func TestRestoreReplacesAndRemovesJournals(t *testing.T)
func TestEmptyVariablesMeanTheDefault(t *testing.T)
```

- [ ] **Step 2: Implement** the packages and commands. `import-catalog` prints the same table as the Python script and
  fails with the same "No Rebrickable CSVs found in …" text. `serve` listens on 8080, creates `photos/` and `crops/`, and
  on SIGTERM waits for running requests. `healthcheck` asks `/api/status`, the first route.
- [ ] **Step 3: Runtime image.** `debian:trixie-slim` with `ca-certificates`, the binary, the frontend in `/app/frontend`;
  user 1000:1000, `VOLUME /data`, `ENTRYPOINT ["brick-tidy"]`, `CMD ["serve"]`, `HEALTHCHECK` with the timings of today's
  Dockerfile, `GOMEMLIMIT=64MiB`, `MALLOC_ARENA_MAX=2`. Check: healthy as 1000:1000 and as 1028:100 with a data
  folder of that user; note the image size.
- [ ] **Step 4: CI.** A job for vet, race tests and `test-parity.sh`; an image job like today's `docker` job, with the
  smoke test, publishing `ghcr.io/frankandreas/brick-tidy/backend-go` as `latest` and `sha-<commit>` from `main` only.
  The OpenCV stage has its own cache scope. Dependabot automerge waits for both jobs. Until task 5, tests of later areas
  are listed in `parity-exceptions.txt`; the 3 of `test_compare_ai.py` stay there for good.
- [ ] **Step 5: All tests pass; commit** `feat: Go server with database, catalog import, backup and restore`.

Then `migration-reviewer`: schema, import transaction, restore.

### Task 3: Sets, projects, parts, viewer, static files

**Files:** Create `internal/match/`, `internal/api/{sets,projects,viewer,static}.go` and tests.
**Reference:** `api/{catalog,projects,viewer}.py`, `matcher.py`, `main.py` (`AppFiles`).

**Consumes:** `catalog`, `db`. **Produces:**

```go
package match
type Item struct{ PartNum string; ColorID, Needed, Present int64 }
func (i Item) Missing() int64
func Status(ctx context.Context, q catalog.Querier, projectID int64, setNum string) ([]Item, error)

package api
func writeDetail(w http.ResponseWriter, status int, detail string) // {"detail": "..."}
type project struct{ ID int64; Name, SetNum, CreatedAt string }
func (s *Server) projectOr404(w http.ResponseWriter, r *http.Request) (project, bool)
```

- [ ] **Step 1: Failing tests.** Port `test_viewer.py` and from `test_api.py`: status and search, creating projects (default
  name, unknown set), manual parts, extra parts, deleting a project. Add:

```go
func TestStaticFilesAnswer304AndRanges(t *testing.T) // If-None-Match -> 304; Range on a photo -> 206
func TestFoldersAreNotListed(t *testing.T)           // /media/photos/, /media/crops/1/, /theme/ -> 404
func TestTheDatabaseIsNotReachable(t *testing.T)     // /media/photos/../brick_tidy.sqlite3, also %2e%2e -> not 200
func TestContentTypes(t *testing.T)                  // js, css, webmanifest, woff2, svg, png as Python serves them
```

- [ ] **Step 2: Implement** the routes under the same paths and status codes (201, 204, 404, 422). Lists are `[]`, never
  `null`. Check in `frontend/app.js` that ids and quantities are sent as numbers.
- [ ] **Step 3: All tests pass; commit** `feat: sets, projects and the frontend from the Go server`.

### Task 4: Outside services, uploads, detections, set identification

**Files:** Create `internal/{ai,recognize}/`, `internal/api/{photos,identify}.go` and tests.
**Reference:** `services/{ai,claude,infomaniak,recognizer,rebrickable,set_identifier}.py`, `api/photos.py`, `main.py`
(provider choice).

**Consumes:** `vision`, `catalog`, `match`, `memtrim`. **Produces:**

```go
package ai
type Block struct{ Text string; Cache bool; JPEG []byte } // JPEG set: a picture
type Error struct{ Message string }
type Client interface {
	Name() string  // "claude" or "infomaniak"
	Model() string
	AskJSON(ctx context.Context, system string, content []Block, schema json.RawMessage) (json.RawMessage, error)
}
func Provider(c config.Config) (string, error)
func New(c config.Config, log *slog.Logger) (Client, error) // nil client: off

package recognize
type Candidate struct{ PartNum, Name string; Score float64; ImgURL *string; Source string; Reason *string; Aliases []string }
type Parts interface{ Recognize(ctx context.Context, path string) ([]Candidate, error) }
type PartFallback interface{ Recognize(ctx context.Context, path string, setParts map[string]string) ([]Candidate, error) }
type Rebrickable interface{ PartsFor(ctx context.Context, d *sql.DB, bricklinkID string) []string }
type Sets interface{ Identify(ctx context.Context, d *sql.DB, paths []string) (SetResult, error) }
type SetResult struct{ Candidates []SetCandidate; Sources, Errors []string }
```

- [ ] **Step 1: Failing tests.** Port `test_ai_provider.py`, `test_rebrickable.py`, `test_set_identifier.py`,
  `test_part_fallback.py` and the rest of `test_api.py`, with `httptest` servers as the fakes. Add:

```go
func TestUploadFinishesWhenThePhoneLeaves(t *testing.T) // client gone while Brickognize works: photo and detections saved
func TestTwoUploadsAtOnce(t *testing.T)                 // two projects, both 201, every detection there
func TestOddBrickognizeAnswers(t *testing.T)            // HTML 200 -> error on the detection; id 3001 -> "3001"; null score -> 0
func TestFailedUploadLeavesNoPhoto(t *testing.T)        // unreadable picture: 415, photos/<id>/ empty
func TestAtMostFourRequestsAtOnce(t *testing.T)         // 9 bricks: the fake sees at most 4 together
func TestClaudeRetriesTwice(t *testing.T)               // 529, 529, 200 -> an answer; 401 -> one request
```

- [ ] **Step 2: Check the Claude request** against Anthropic's current documentation (claude-api skill, docs server): the
  fallback beta header, `output_config`, `cache_control`. A mismatch with Python is reported, not silently fixed.
- [ ] **Step 3: Implement.** Order of an upload: file to disk, `Detect`, then per crop `MeasureColor` and Brickognize with
  four workers and the AI if unsure, then aliases, then one short transaction. After the body has arrived, work on
  `context.WithoutCancel`. Call `memtrim.Soon()` at the end, also after an error. Prompts, schemas and error texts are
  copied word for word. Suggestions and "wanted" follow `serialize_detection`, including stable sorting and Python's
  `round(x, 1)`.
- [ ] **Step 4: Time limits** for the whole request: Brickognize 60 s, Rebrickable 30 s, Infomaniak 180 s, Claude 10 min.
- [ ] **Step 5: All tests pass**, `-race` too; commit `feat: photo upload, recognition and set identification in Go`.

Then `migration-reviewer`: paths and file names from uploads, secrets in errors, transactions, cancelled requests.

### Task 5: Proof against Python (`migration-verifier`)

**Files:** Create `scripts/{contract-check.sh,contract_session.py,measure-memory.sh}`, adapted from family-hub `1d411b4`.

- [ ] **Step 1: Parity.** `test-parity.sh` passes with only the 3 `test_compare_ai.py` tests excepted.
- [ ] **Step 2: Contract check.** Both images, fresh data, fakes for all four services, a network that leads nowhere else.
  One session over all routes, with refusals (404, 415, 422), Brickognize down, an unsure answer with each AI, and the
  static files' headers. Compares status, values and `detail`; stored rows too. Then each goes on with the other's data
  folder.
- [ ] **Step 3: Memory and time** as in the spec's table, both images at the same settings, one after the other so they
  don't disturb each other. Targets: 40, 80 and 300 MiB; an upload no slower than Python's.
- [ ] **Step 4:** Run `compare-vision.sh` once more. Every difference is fixed or added to the spec. Commit
  `test: the Go backend against Python`.

### Task 6: The switch, review, PR

**Files:** Modify `scripts/nas-update.sh`, `docs/deploy-nas.md`, `docker-compose.nas.yml` (comments), `README.md`,
`.github/workflows/ci.yml`. Create `scripts/test-nas-update.sh`.

- [ ] **Step 1: The test first.** From brightville `7d6810a`, for one service and one port, in parallel CI parts:
  nothing new; new image; Python → Go and back; a version that never gets healthy is rolled back, database included; a run
  that was killed is finished or undone by the next; no database yet; the app stopped. It fails with today's script.
- [ ] **Step 2: The script.** Backup and restore through `brick-tidy backup|restore` in a Go image and Python's `sqlite3` in
  a Python one, chosen by what the image contains. Keep: the `.partial` file, taking over a stale lock, `:previous`, the
  check for a stack from another folder. It must also work with the hub gate's `compose.yaml`, which has a second
  service. `shellcheck` is clean.
- [ ] **Step 3: Docs.** "Trying the Go backend" in `docs/deploy-nas.md`: before the switch, the one changed line, running
  the script (never `docker compose up`), the checklist (open at home and through the hub, start a project, upload a
  photo, find a brick, memory, the next morning's log), the way back. The import command for each image. A line in the
  README.
- [ ] **Step 4: Whole-branch review** by `migration-reviewer`, then fixes, then all checks once more.
- [ ] **Step 5:** Push and open the PR `feat: Go backend (drop-in for the Python one)`, with the measured numbers and the
  deliberate differences. Follow CI until it is green.

Merging, making the package public and the NAS are Andreas's.

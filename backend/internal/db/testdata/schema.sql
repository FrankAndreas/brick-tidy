-- index ix_inventories_set inventories
CREATE INDEX ix_inventories_set ON inventories(set_num);

-- index ix_inventory_minifigs_inv inventory_minifigs
CREATE INDEX ix_inventory_minifigs_inv ON inventory_minifigs(inventory_id);

-- index ix_inventory_parts_inv inventory_parts
CREATE INDEX ix_inventory_parts_inv ON inventory_parts(inventory_id);

-- index ix_part_rel_child part_relationships
CREATE INDEX ix_part_rel_child ON part_relationships(child_part_num);

-- index ix_part_rel_parent part_relationships
CREATE INDEX ix_part_rel_parent ON part_relationships(parent_part_num);

-- index ix_project_parts_project project_parts
CREATE INDEX ix_project_parts_project ON project_parts(project_id);

-- index sqlite_autoindex_bricklink_parts_1 bricklink_parts

-- index sqlite_autoindex_parts_1 parts

-- index sqlite_autoindex_sets_1 sets

-- table bricklink_parts bricklink_parts
CREATE TABLE bricklink_parts (
    bricklink_id TEXT PRIMARY KEY,
    part_nums    TEXT NOT NULL
);

-- table colors colors
CREATE TABLE colors (
    id        INTEGER PRIMARY KEY,
    name      TEXT NOT NULL,
    rgb       TEXT,
    is_trans  INTEGER NOT NULL DEFAULT 0
);

-- table detections detections
CREATE TABLE detections (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    photo_id   INTEGER NOT NULL REFERENCES photos(id) ON DELETE CASCADE,
    crop_path  TEXT NOT NULL,
    bbox       TEXT,
    candidates TEXT NOT NULL DEFAULT '[]',
    error      TEXT,
    color      TEXT,  -- measured brick color, "RRGGBB"
    status     TEXT NOT NULL DEFAULT 'pending'
               CHECK (status IN ('pending', 'confirmed', 'rejected')),
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- table inventories inventories
CREATE TABLE inventories (
    id      INTEGER PRIMARY KEY,
    version INTEGER NOT NULL,
    set_num TEXT NOT NULL
);

-- table inventory_minifigs inventory_minifigs
CREATE TABLE inventory_minifigs (
    inventory_id INTEGER NOT NULL,
    fig_num      TEXT NOT NULL,
    quantity     INTEGER NOT NULL
);

-- table inventory_parts inventory_parts
CREATE TABLE inventory_parts (
    inventory_id INTEGER NOT NULL,
    part_num     TEXT NOT NULL,
    color_id     INTEGER NOT NULL,
    quantity     INTEGER NOT NULL,
    is_spare     INTEGER NOT NULL DEFAULT 0,
    img_url      TEXT
);

-- table part_relationships part_relationships
CREATE TABLE part_relationships (
    rel_type        TEXT NOT NULL,
    child_part_num  TEXT NOT NULL,
    parent_part_num TEXT NOT NULL
);

-- table parts parts
CREATE TABLE parts (
    part_num    TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    part_cat_id INTEGER
);

-- table photos photos
CREATE TABLE photos (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('build', 'pile')),
    path       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- table project_parts project_parts
CREATE TABLE project_parts (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    part_num     TEXT NOT NULL,
    color_id     INTEGER NOT NULL,
    quantity     INTEGER NOT NULL CHECK (quantity > 0),
    source       TEXT NOT NULL CHECK (source IN ('build', 'found')),
    detection_id INTEGER REFERENCES detections(id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- table projects projects
CREATE TABLE projects (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT NOT NULL,
    set_num    TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- table sets sets
CREATE TABLE sets (
    set_num   TEXT PRIMARY KEY,
    name      TEXT NOT NULL,
    year      INTEGER,
    theme_id  INTEGER,
    num_parts INTEGER,
    img_url   TEXT
);

-- table sqlite_sequence sqlite_sequence
CREATE TABLE sqlite_sequence(name,seq);


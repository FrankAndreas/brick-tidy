package catalog

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/db"
)

const fixtures = "testdata/fixtures" // copies of backend/tests/fixtures

var ctx = context.Background()

func catalogDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "brick_tidy.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := ImportDirectory(ctx, d, fixtures); err != nil {
		t.Fatal(err)
	}
	return d
}

func count(t *testing.T, d *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNormalizeSetNum(t *testing.T) {
	if got := NormalizeSetNum(" 10696 "); got != "10696-1" {
		t.Error(got)
	}
	if got := NormalizeSetNum("10696-2"); got != "10696-2" {
		t.Error(got)
	}
}

func TestImportParsesBoolsAndRows(t *testing.T) {
	d := catalogDB(t)
	if n := count(t, d, "SELECT is_trans FROM colors WHERE id = 4"); n != 0 {
		t.Error("is_trans", n)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM inventory_parts WHERE is_spare = 1"); n != 1 {
		t.Error("spares", n)
	}
	set, err := GetSet(ctx, d, "1234")
	if err != nil || set == nil || set.Name != "Test House" {
		t.Error(set, err)
	}
}

func TestReimportReplacesRows(t *testing.T) {
	d := catalogDB(t)
	counts, err := ImportDirectory(ctx, d, fixtures)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM inventory_parts"); n != 6 {
		t.Error("rows", n)
	}
	want := map[string]int{"colors": 3, "parts": 6, "sets": 2, "inventories": 3, "inventory_parts": 6,
		"inventory_minifigs": 1, "part_relationships": 3}
	if !maps.Equal(counts, want) {
		t.Error("counts", counts)
	}
}

func TestInventoryUsesLatestVersionSkipsSparesAndIncludesMinifigs(t *testing.T) {
	got, err := Inventory(ctx, catalogDB(t), "1234")
	want := []Item{{"3001", 4, 4}, {"3001", 71, 1}, {"3003", 0, 2}, {"973c01", 4, 2}}
	if err != nil || !slices.Equal(got, want) {
		t.Error(got, err)
	}
}

func TestUnknownSetHasEmptyInventory(t *testing.T) {
	got, err := Inventory(ctx, catalogDB(t), "9999")
	if err != nil || got == nil || len(got) != 0 {
		t.Error(got, err)
	}
}

func TestEquivalentPartsFollowMoldsAndPrints(t *testing.T) {
	d := catalogDB(t)
	for part, want := range map[string][]string{
		"3003a": {"3003a", "3003"},
		"3003":  {"3003", "3003a"},
		"973":   {"973", "973c01"},
		"3001":  {"3001", "3001pr0001"},
		"nope":  {"nope"},
	} {
		got, err := Equivalents(ctx, d, part)
		if err != nil || !slices.Equal(got, want) {
			t.Error(part, got, err)
		}
	}
}

func TestCatalogAliasesMapBricklinkIdsWithoutNetwork(t *testing.T) {
	d := catalogDB(t)
	for part, want := range map[string][]string{
		"3001":       {"3001"},
		"98138pb007": {"98138"},          // BrickLink print -> base part
		"4032":       {"4032a", "4032b"}, // variant letter
		"4073":       {},
	} {
		got, err := Aliases(ctx, d, part)
		if err != nil || got == nil || !slices.Equal(got, want) {
			t.Error(part, got, err)
		}
	}
}

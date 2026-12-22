// Package catalog is the Rebrickable catalog: the CSV import and the lookups of inventory.py.
package catalog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Querier is what the lookups need: *sql.DB and *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Set is one row of the table sets, as the API sends it.
type Set struct {
	SetNum   string  `json:"set_num"`
	Name     string  `json:"name"`
	Year     *int64  `json:"year"`
	ThemeID  *int64  `json:"theme_id"`
	NumParts *int64  `json:"num_parts"`
	ImgURL   *string `json:"img_url"`
}

// Item is how many of one part in one color a set has.
type Item struct {
	PartNum  string `json:"part_num"`
	ColorID  int64  `json:"color_id"`
	Quantity int64  `json:"quantity"`
}

const setColumns = "set_num, name, year, theme_id, num_parts, img_url"

// NormalizeSetNum turns "10696" into "10696-1": set numbers in Rebrickable always carry a variant suffix.
func NormalizeSetNum(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "-") {
		return s
	}
	return s + "-1"
}

// Loaded tells whether a catalog has been imported.
func Loaded(ctx context.Context, q Querier) (bool, error) {
	return exists(ctx, q, "SELECT 1 FROM inventories LIMIT 1")
}

func exists(ctx context.Context, q Querier, query string, args ...any) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// GetSet is the set of that number, nil if it is unknown.
func GetSet(ctx context.Context, q Querier, setNum string) (*Set, error) {
	sets, err := querySets(ctx, q, "SELECT "+setColumns+" FROM sets WHERE set_num = ?", NormalizeSetNum(setNum))
	if err != nil || len(sets) == 0 {
		return nil, err
	}
	return &sets[0], nil
}

// SearchSets finds sets by number or name: exact set numbers ("10696" for "10696-1") first, then the newest, 20 at
// most.
func SearchSets(ctx context.Context, q Querier, query string) ([]Set, error) {
	query = strings.TrimSpace(query)
	like := "%" + query + "%"
	return querySets(ctx, q, "SELECT "+setColumns+" FROM sets WHERE set_num LIKE ? OR name LIKE ?"+
		" ORDER BY (set_num = ? OR set_num LIKE ?) DESC, year DESC, set_num LIMIT 20",
		like, like, query, query+"-%")
}

func querySets(ctx context.Context, q Querier, query string, args ...any) ([]Set, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sets := []Set{}
	for rows.Next() {
		var s Set
		if err := rows.Scan(&s.SetNum, &s.Name, &s.Year, &s.ThemeID, &s.NumParts, &s.ImgURL); err != nil {
			return nil, err
		}
		sets = append(sets, s)
	}
	return sets, rows.Err()
}

// latestInventory is the id of the set's (or minifig's) newest inventory; ok is false if it has none.
func latestInventory(ctx context.Context, q Querier, setNum string) (id int64, ok bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT id FROM inventories WHERE set_num = ? ORDER BY version DESC LIMIT 1",
		setNum).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// Inventory is the non-spare parts of a set, those of its minifigs included, sorted by part and color. Each query is
// read to its end before the next: there is one connection.
func Inventory(ctx context.Context, q Querier, setNum string) ([]Item, error) {
	id, ok, err := latestInventory(ctx, q, NormalizeSetNum(setNum))
	if err != nil || !ok {
		return []Item{}, err
	}
	type key struct {
		part  string
		color int64
	}
	totals := map[key]int64{}
	addParts := func(inventory, times int64) error {
		rows, err := q.QueryContext(ctx,
			"SELECT part_num, color_id, quantity FROM inventory_parts WHERE inventory_id = ? AND is_spare = 0", inventory)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k key
			var quantity int64
			if err := rows.Scan(&k.part, &k.color, &quantity); err != nil {
				return err
			}
			totals[k] += quantity * times
		}
		return rows.Err()
	}
	if err := addParts(id, 1); err != nil {
		return nil, err
	}

	type fig struct {
		num      string
		quantity int64
	}
	var figs []fig
	rows, err := q.QueryContext(ctx, "SELECT fig_num, quantity FROM inventory_minifigs WHERE inventory_id = ?", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f fig
		if err := rows.Scan(&f.num, &f.quantity); err != nil {
			return nil, err
		}
		figs = append(figs, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for _, f := range figs {
		figInventory, ok, err := latestInventory(ctx, q, f.num)
		if err != nil {
			return nil, err
		}
		if ok {
			if err := addParts(figInventory, f.quantity); err != nil {
				return nil, err
			}
		}
	}

	items := make([]Item, 0, len(totals))
	for k, quantity := range totals {
		items = append(items, Item{PartNum: k.part, ColorID: k.color, Quantity: quantity})
	}
	slices.SortFunc(items, func(a, b Item) int {
		return cmp.Or(strings.Compare(a.PartNum, b.PartNum), cmp.Compare(a.ColorID, b.ColorID))
	})
	return items, nil
}

// Equivalents are the part numbers that may be the same brick as partNum, itself first.
//
// Recognizers use BrickLink IDs, which sometimes differ from Rebrickable's (e.g. BrickLink 61678 is Rebrickable
// 11153). Rebrickable links them as mold variants or alternates; printed versions of any of these are included too.
func Equivalents(ctx context.Context, q Querier, partNum string) ([]string, error) {
	others, err := queryStrings(ctx, q, `
		WITH RECURSIVE molds(p) AS (
			SELECT ?
			UNION
			SELECT r.parent_part_num FROM part_relationships r JOIN molds ON r.child_part_num = molds.p
			 WHERE r.rel_type IN ('M', 'A')
			UNION
			SELECT r.child_part_num FROM part_relationships r JOIN molds ON r.parent_part_num = molds.p
			 WHERE r.rel_type IN ('M', 'A')
		)
		SELECT p FROM molds
		UNION
		SELECT child_part_num FROM part_relationships
		 WHERE rel_type = 'P' AND parent_part_num IN (SELECT p FROM molds)`, partNum)
	if err != nil {
		return nil, err
	}
	slices.Sort(others)
	others = slices.DeleteFunc(slices.Compact(others), func(p string) bool { return p == partNum })
	return append([]string{partNum}, others...), nil
}

// BrickLink names printed parts like "98138pb007"; Rebrickable uses "98138pr0008". Digits and letters are any
// script's, as Python's \d and \w.
var printSuffix = regexp.MustCompile(`^(\p{Nd}+[a-z]?)(?:pb|pr|px|pat|p)[\p{L}\p{N}_]+\n?$`)

// Aliases are the Rebrickable part numbers for a recognizer's (BrickLink) part ID, without network: the ID itself if
// it is in the catalog; otherwise the unprinted base part ("98138pb007" is "98138"), or the mold variants with a
// letter suffix ("4032" is "4032a" and "4032b"). Empty if none of these exist.
func Aliases(ctx context.Context, q Querier, partNum string) ([]string, error) {
	candidates := []string{partNum}
	if match := printSuffix.FindStringSubmatch(partNum); match != nil {
		candidates = append(candidates, match[1])
	}
	for _, c := range candidates {
		found, err := exists(ctx, q, "SELECT 1 FROM parts WHERE part_num = ?", c)
		if err != nil {
			return nil, err
		}
		if found {
			return []string{c}, nil
		}
	}
	return queryStrings(ctx, q, "SELECT part_num FROM parts WHERE part_num GLOB ? ORDER BY part_num", partNum+"[a-z]")
}

func queryStrings(ctx context.Context, q Querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		found = append(found, s)
	}
	return found, rows.Err()
}

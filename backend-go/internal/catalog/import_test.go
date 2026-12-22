package catalog

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func csvDir(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func gzipped(text string) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write([]byte(text))
	w.Close()
	return buf.Bytes()
}

func dump(t *testing.T, d *sql.DB) string {
	t.Helper()
	var all strings.Builder
	for _, table := range []string{"colors", "parts", "sets", "inventories", "inventory_parts", "inventory_minifigs",
		"part_relationships", "projects", "project_parts"} {
		rows, err := d.Query("SELECT * FROM " + table)
		if err != nil {
			t.Fatal(err)
		}
		columns, _ := rows.Columns()
		for rows.Next() {
			values := make([]sql.NullString, len(columns))
			into := make([]any, len(columns))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			all.WriteString(table)
			for _, v := range values {
				all.WriteString("|" + v.String)
			}
			all.WriteString("\n")
		}
		rows.Close()
	}
	return all.String()
}

func TestBrokenCSVKeepsTheOldCatalog(t *testing.T) {
	d := catalogDB(t)
	if _, err := d.Exec(`INSERT INTO projects (name, set_num) VALUES ('House', '1234-1');
		INSERT INTO project_parts (project_id, part_num, color_id, quantity, source) VALUES (1, '3001', 4, 1, 'build')`); err != nil {
		t.Fatal(err)
	}
	before := dump(t, d)
	long := "part_num,name,part_cat_id\n1,a,1\n" + strings.Repeat("2,b,1\n", 5000)
	whole := gzipped(long)
	// colors.csv is read before parts.csv, and is fine: its rows must not stay either
	colors := []byte("id,name,rgb,is_trans\n9,New,000000,f\n")
	for name, files := range map[string]map[string][]byte{
		"not gzip":                 {"parts.csv.gz": []byte("<html>Not found</html>")},
		"a cut-off gzip file":      {"parts.csv.gz": whole[:len(whole)/2]},
		"a gzip file, no checksum": {"parts.csv.gz": whole[:len(whole)-8]},
		"an empty gzip file":       {"parts.csv.gz": {}},
		"not UTF-8":                {"parts.csv": []byte("part_num,name,part_cat_id\n1,\xff,1\n")},
		"a row without its name":   {"parts.csv": []byte("part_num,name,part_cat_id\n1\n")},
		"a row without its flag":   {"inventory_parts.csv": []byte("inventory_id,part_num,color_id,quantity,is_spare\n1,2,3\n")},
		"no column for the flag":   {"inventory_parts.csv": []byte("inventory_id,part_num,color_id,quantity\n1,2,3,4\n")},
		"another file":             {"sets.csv": []byte("id,title\n1,x\n")},
		"a quote that never closes": {"parts.csv": []byte("part_num,name,part_cat_id\n1,\"a,1\n" +
			strings.Repeat("2,b,1\n", 30000))},
	} {
		files["colors.csv"] = colors
		if counts, err := ImportDirectory(ctx, d, csvDir(t, files)); err == nil {
			t.Errorf("%s was imported: %v", name, counts)
		}
		if got := dump(t, d); got != before {
			t.Errorf("%s: the database changed:\n%s", name, got)
		}
	}
}

func TestImportReadsGzipAndKeepsOtherTables(t *testing.T) {
	d := catalogDB(t)
	// An empty file empties its table, as Python does; a .csv wins over a .csv.gz
	dir := csvDir(t, map[string][]byte{
		"colors.csv":    nil,
		"parts.csv.gz":  gzipped("part_num,name,part_cat_id,extra\r\n5,\"Two\r\nlines\",,x\r\n5,Again,7,x\r\n\r\n6,Six,\r\n"),
		"sets.csv":      []byte("set_num,name\n1-1,One\n"),
		"sets.csv.gz":   []byte("broken"),
		"unrelated.csv": []byte("x\n"),
	})
	counts, err := ImportDirectory(ctx, d, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 3 || counts["colors"] != 0 || counts["parts"] != 3 || counts["sets"] != 1 {
		t.Error("counts", counts)
	}
	got := dump(t, d)
	for _, want := range []string{"parts|5|Again|7\n", "parts|6|Six|\n", "sets|1-1|One||||\n", "inventories|1|1|1234-1\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "colors|") || strings.Contains(got, "parts|3001|Brick") {
		t.Error("old rows stayed:\n" + got)
	}
}

func TestADirectoryWithoutCSVsImportsNothing(t *testing.T) {
	d := catalogDB(t)
	before := dump(t, d)
	counts, err := ImportDirectory(ctx, d, filepath.Join(t.TempDir(), "none"))
	if err != nil || len(counts) != 0 || dump(t, d) != before {
		t.Error(counts, err)
	}
}

func TestSearchSetsPutsTheExactNumberFirst(t *testing.T) {
	d := catalogDB(t)
	if _, err := ImportDirectory(ctx, d, csvDir(t, map[string][]byte{"sets.csv": []byte(
		"set_num,name,year,theme_id,num_parts,img_url\n" +
			"41234-1,Newer,2024,1,1,\n1234-1,Test House,2020,1,7,https://example.com/1234.jpg\n1234-2,Variant,2019,1,1,\n")})); err != nil {
		t.Fatal(err)
	}
	found, err := SearchSets(ctx, d, " 1234 ")
	if err != nil {
		t.Fatal(err)
	}
	var numbers []string
	for _, s := range found {
		numbers = append(numbers, s.SetNum)
	}
	if !slices.Equal(numbers, []string{"1234-1", "1234-2", "41234-1"}) {
		t.Error(numbers)
	}
	if s := found[0]; *s.Year != 2020 || *s.ThemeID != 1 || *s.NumParts != 7 || *s.ImgURL != "https://example.com/1234.jpg" {
		t.Error(s)
	}
	none, err := SearchSets(ctx, d, "nothing")
	if err != nil || none == nil || len(none) != 0 {
		t.Error(none, err)
	}
	unknown, err := GetSet(ctx, d, "9999")
	if err != nil || unknown != nil {
		t.Error(unknown, err)
	}
	if loaded, err := Loaded(ctx, d); err != nil || !loaded {
		t.Error(loaded, err)
	}
}

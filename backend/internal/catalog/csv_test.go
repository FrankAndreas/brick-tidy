package catalog

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

func readAll(text string) ([][]string, error) {
	r := newCSVReader(bufio.NewReader(strings.NewReader(text)))
	rows := [][]string{}
	for {
		row, err := r.read()
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, append([]string{}, row...))
	}
}

// testdata/python_csv.json is what Python's csv module (the released image) makes of odd texts.
func TestCSVIsReadAsByPython(t *testing.T) {
	data, err := os.ReadFile("testdata/python_csv.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In    string
		Rows  [][]string
		Error string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		rows, err := readAll(c.In)
		switch {
		case c.Error != "":
			if err == nil {
				t.Errorf("%q: read as %q, Python refuses it: %s", c.In, rows, c.Error)
			}
		case err != nil || !reflect.DeepEqual(rows, c.Rows):
			t.Errorf("%q: %q (%v), Python reads %q", c.In, rows, err, c.Rows)
		}
	}
}

// Python's field_size_limit: it stops a stray quote from taking the rest of a file as one field.
func TestAFieldHasPythonsSizeLimit(t *testing.T) {
	if _, err := readAll("a," + strings.Repeat("é", 131072) + "\n"); err != nil {
		t.Error(err)
	}
	if _, err := readAll(`"` + strings.Repeat("é", 131073)); err == nil {
		t.Error("no error")
	}
}

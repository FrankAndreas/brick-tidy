// Package match diffs a set's inventory against the parts known to be present: matcher.py.
package match

import (
	"context"

	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
)

// Item is one line of a set's inventory: how many are needed and how many are present.
type Item struct {
	PartNum                  string
	ColorID, Needed, Present int64
}

// Missing is how many are still to be found; extra parts don't count.
func (i Item) Missing() int64 { return max(i.Needed-i.Present, 0) }

// Status is every line of the set's inventory with the project's parts counted against it. Each query is read to its
// end before the next: there is one connection.
func Status(ctx context.Context, q catalog.Querier, projectID int64, setNum string) ([]Item, error) {
	present, err := presentParts(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	inventory, err := catalog.Inventory(ctx, q, setNum)
	if err != nil {
		return nil, err
	}
	items := make([]Item, len(inventory))
	for i, line := range inventory {
		items[i] = Item{PartNum: line.PartNum, ColorID: line.ColorID, Needed: line.Quantity,
			Present: present[key{line.PartNum, line.ColorID}]}
	}
	return items, nil
}

type key struct {
	part  string
	color int64
}

func presentParts(ctx context.Context, q catalog.Querier, projectID int64) (map[key]int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT part_num, color_id, SUM(quantity) FROM project_parts"+
		" WHERE project_id = ? GROUP BY part_num, color_id", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	present := map[key]int64{}
	for rows.Next() {
		var k key
		var quantity int64
		if err := rows.Scan(&k.part, &k.color, &quantity); err != nil {
			return nil, err
		}
		present[k] = quantity
	}
	return present, rows.Err()
}

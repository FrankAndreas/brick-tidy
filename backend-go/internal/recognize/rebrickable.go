package recognize

// Optional Rebrickable API lookups (needs REBRICKABLE_API_KEY), cached in SQLite.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/standstill"
)

// RebrickableClient looks BrickLink part IDs up.
type RebrickableClient struct {
	URL     string
	HTTP    *http.Client
	Timeout time.Duration // without progress
	key     string
}

// NewRebrickable asks Rebrickable with that API key.
func NewRebrickable(key string) *RebrickableClient {
	return &RebrickableClient{URL: "https://rebrickable.com/api/v3/lego/parts/", HTTP: noRedirect(),
		Timeout: 15 * time.Second, key: key}
}

// PartsFor gives the Rebrickable part numbers for a BrickLink part ID (e.g. 4073 is 6141), empty if there are none or
// they can't be had. Answers, "no match" included, are cached; failed requests are not. No transaction is open while
// Rebrickable is asked.
func (c *RebrickableClient) PartsFor(ctx context.Context, d *sql.DB, bricklinkID string) []string {
	var cached string
	err := d.QueryRowContext(ctx, "SELECT part_nums FROM bricklink_parts WHERE bricklink_id = ?", bricklinkID).Scan(&cached)
	if err == nil {
		nums := []string{}
		if err := json.Unmarshal([]byte(cached), &nums); err != nil {
			slog.Warn("reading cached part numbers", "error", err)
			return []string{}
		}
		return nums
	}
	if !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("reading cached part numbers", "error", err)
		return []string{}
	}
	nums, ok := c.ask(ctx, bricklinkID)
	if !ok {
		return []string{}
	}
	encoded, err := json.Marshal(nums)
	if err == nil {
		_, err = d.ExecContext(ctx, "INSERT OR REPLACE INTO bricklink_parts (bricklink_id, part_nums) VALUES (?, ?)",
			bricklinkID, string(encoded))
	}
	if err != nil {
		slog.Warn("caching part numbers", "error", err)
	}
	return nums
}

// ask is the request; ok is false when it failed.
func (c *RebrickableClient) ask(ctx context.Context, bricklinkID string) (nums []string, ok bool) {
	ctx, watch, stop := standstill.Start(ctx, c.Timeout)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.URL+"?"+url.Values{"bricklink_id": {bricklinkID}}.Encode(), nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "key "+c.key)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(watch.Reader(resp.Body), maxAnswer))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return nil, false
	}
	var results []map[string]json.RawMessage
	if raw, given := payload["results"]; given && (json.Unmarshal(raw, &results) != nil || results == nil) {
		return nil, false
	}
	nums = []string{}
	for _, result := range results {
		num, ok := scalar(result["part_num"])
		if !ok {
			return nil, false
		}
		nums = append(nums, num)
	}
	return nums, true
}

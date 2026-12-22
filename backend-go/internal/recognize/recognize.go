// Package recognize asks the services about photos: Brickognize for parts and sets, the AI as fallback for unsure ones
// (recognizer.py and set_identifier.py), and Rebrickable for part numbers (rebrickable.py).
package recognize

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/frankandreas/brick-tidy/backend-go/internal/ai"
)

// Error is a service that could not answer; its message is shown to the user. Any other error is one Python did not
// plan for.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// Candidate is a part a crop may show, as it is stored with the detection.
type Candidate struct {
	PartNum string   `json:"part_num"`
	Name    string   `json:"name"`
	Score   float64  `json:"score"`
	ImgURL  *string  `json:"img_url"`
	Source  string   `json:"source"`  // "brickognize", or the AI provider: "infomaniak" or "claude"
	Reason  *string  `json:"reason"`  // the AI's explanation
	Aliases []string `json:"aliases"` // Rebrickable part numbers, filled in after recognition
}

// Parts recognizes the part in a crop.
type Parts interface {
	Recognize(ctx context.Context, path string) ([]Candidate, error)
}

// PartFallback recognizes a crop as one of the set's parts (number to name).
type PartFallback interface {
	Recognize(ctx context.Context, path string, setParts map[string]string) ([]Candidate, error)
}

// Rebrickable knows the part numbers for a BrickLink part ID.
type Rebrickable interface {
	PartsFor(ctx context.Context, d *sql.DB, bricklinkID string) []string
}

const partSystem = "You identify a single LEGO part in a photo. It belongs to the set whose parts list is given" +
	" (Rebrickable part numbers and names). Choose up to 3 parts from that list that the photo most likely shows," +
	" most likely first, with a short reason. \"confidence\" is your probability from 0 to 1. Ignore the color; it is" +
	" checked separately. Return an empty list if the photo shows no part from the list."

// PartSchema is what the AI answers for a crop, written as Python's json.dumps does.
const PartSchema = `{"type": "object", "properties": {"candidates": {"type": "array", "items": {"type": "object", ` +
	`"properties": {"part_num": {"type": "string"}, "confidence": {"type": "number"}, "reason": {"type": "string"}}, ` +
	`"required": ["part_num", "confidence", "reason"], "additionalProperties": false}}}, ` +
	`"required": ["candidates"], "additionalProperties": false}`

// AIParts is the fallback for crops Brickognize is unsure about: the AI picks from the set's parts.
type AIParts struct{ AI ai.Client }

// Recognize asks the AI which of the set's parts the crop shows.
func (a *AIParts) Recognize(ctx context.Context, path string, setParts map[string]string) ([]Candidate, error) {
	var list []string
	for _, num := range slices.Sorted(maps.Keys(setParts)) {
		list = append(list, num+"\t"+setParts[num])
	}
	picture, err := ai.Image(ctx, path)
	if err != nil {
		return nil, err
	}
	content := []ai.Block{
		// The list is the same for every crop of a project: cache it.
		{Text: "Parts list:\n" + strings.Join(list, "\n"), Cache: true},
		picture,
		{Text: "Which part from the list is this?"},
	}
	var answer []struct {
		PartNum    *string  `json:"part_num"`
		Confidence *float64 `json:"confidence"`
		Reason     *string  `json:"reason"`
	}
	if err := ask(ctx, a.AI, partSystem, content, PartSchema, &answer); err != nil {
		return nil, err
	}
	candidates := []Candidate{}
	for _, c := range answer {
		if c.PartNum == nil {
			return nil, errIncomplete
		}
		name, ok := setParts[*c.PartNum]
		if !ok { // only parts that are really in the list
			continue
		}
		if c.Confidence == nil || c.Reason == nil {
			return nil, errIncomplete
		}
		candidates = append(candidates, Candidate{PartNum: *c.PartNum, Name: name, Score: min(max(*c.Confidence, 0), 1),
			Source: a.AI.Name(), Reason: orNil(*c.Reason)})
	}
	return candidates, nil
}

// errorOf is the *Error in err, if it is one.
func errorOf(err error) (*Error, bool) {
	var failed *Error
	ok := errors.As(err, &failed)
	return failed, ok
}

// orNil is nil for an empty string.
func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// errIncomplete is an answer without a key the schema requires, which Python answers with a 500.
var errIncomplete = errors.New("the AI's answer lacks a key")

// ask asks the AI and reads the answer's candidates into target. The provider's own failures become an *Error.
func ask(ctx context.Context, client ai.Client, system string, content []ai.Block, schema string, target any) error {
	answer, err := client.AskJSON(ctx, system, content, json.RawMessage(schema))
	var failed *ai.Error
	if errors.As(err, &failed) {
		return &Error{failed.Message}
	}
	if err != nil {
		return err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(answer, &object); err != nil {
		return fmt.Errorf("the AI's answer: %w", err)
	}
	candidates, ok := object["candidates"]
	if !ok {
		return errIncomplete
	}
	if err := json.Unmarshal(candidates, target); err != nil {
		return fmt.Errorf("the AI's answer: %w", err)
	}
	return nil
}

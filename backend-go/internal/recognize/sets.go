package recognize

// Set identification from photos: Brickognize first, an AI as fallback (set_identifier.py). Both only suggest
// candidates; the user confirms the set. Candidates are checked against the Rebrickable catalog so that only sets with a
// known inventory are offered.

import (
	"cmp"
	"context"
	"database/sql"
	"net/http"
	"slices"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/ai"
	"github.com/frankandreas/brick-tidy/backend-go/internal/catalog"
)

// SetGuess is what one service says the photos show.
type SetGuess struct {
	SetNum   string
	Score    float64
	Source   string  // "brickognize", or the AI provider: "infomaniak" or "claude"
	Evidence *string // the AI's reason, e.g. a set number read on the box
}

// SetCandidate is a set of the catalog that was suggested.
type SetCandidate struct {
	catalog.Set
	Score    float64  `json:"score"`
	Sources  []string `json:"sources"`
	Evidence *string  `json:"evidence"`
}

// SetResult is the answer to a set identification.
type SetResult struct {
	Candidates []SetCandidate `json:"candidates"`
	Sources    []string       `json:"sources"` // services that answered
	Errors     []string       `json:"errors"`
}

// Sets identifies the set the photos show.
type Sets interface {
	Identify(ctx context.Context, d *sql.DB, paths []string) (SetResult, error)
}

// BrickognizeSets is Brickognize's set recognition; several views of one model can be sent at once.
type BrickognizeSets struct {
	URL     string
	HTTP    *http.Client
	Timeout time.Duration
}

// NewBrickognizeSets asks the set endpoint at url.
func NewBrickognizeSets(url string) *BrickognizeSets {
	return &BrickognizeSets{URL: url, HTTP: noRedirect(), Timeout: brickognizeTimeout}
}

// Identify gives the best set candidates for the photos.
func (b *BrickognizeSets) Identify(ctx context.Context, paths []string) ([]SetGuess, error) {
	items, err := askBrickognize(ctx, b.HTTP, b.URL, b.Timeout, paths, "set")
	if err != nil {
		return nil, err
	}
	guesses := make([]SetGuess, len(items))
	for i, item := range items {
		guesses[i] = SetGuess{SetNum: catalog.NormalizeSetNum(item.id), Score: item.score, Source: "brickognize"}
	}
	return guesses, nil
}

const setSystem = "You identify official LEGO sets from photos. The photos may show a partially assembled model, the" +
	" box, building instructions, stickers or loose parts of one set.\n\n" +
	"Return up to 5 candidate sets, most likely first. Use Rebrickable set numbers with the variant suffix, e.g." +
	" \"10696-1\". If a set number is printed or readable anywhere in the photos, list that set first and say where you" +
	" read it in \"evidence\"; otherwise name the features that point to the set. \"confidence\" is your probability" +
	" from 0 to 1 that the candidate is correct. Return an empty list if the photos do not show LEGO."

// SetSchema is what the AI answers for a set, written as Python's json.dumps does.
const SetSchema = `{"type": "object", "properties": {"candidates": {"type": "array", "items": {"type": "object", ` +
	`"properties": {"set_num": {"type": "string"}, "name": {"type": "string"}, "confidence": {"type": "number"}, ` +
	`"evidence": {"type": "string"}}, "required": ["set_num", "name", "confidence", "evidence"], ` +
	`"additionalProperties": false}}}, "required": ["candidates"], "additionalProperties": false}`

// AISets asks the AI which set the photos show.
type AISets struct{ AI ai.Client }

// Identify gives the AI's candidates. A photo that can't be read is vision.ErrUnreadable.
func (a *AISets) Identify(ctx context.Context, paths []string) ([]SetGuess, error) {
	var content []ai.Block
	for _, path := range paths {
		picture, err := ai.Image(ctx, path)
		if err != nil {
			return nil, err
		}
		content = append(content, picture)
	}
	content = append(content, ai.Block{Text: "Which LEGO set is this?"})
	var answer []struct {
		SetNum     *string  `json:"set_num"`
		Confidence *float64 `json:"confidence"`
		Evidence   *string  `json:"evidence"`
	}
	if err := ask(ctx, a.AI, setSystem, content, SetSchema, &answer); err != nil {
		return nil, err
	}
	guesses := make([]SetGuess, len(answer))
	for i, c := range answer {
		if c.SetNum == nil || c.Confidence == nil || c.Evidence == nil {
			return nil, errIncomplete
		}
		guesses[i] = SetGuess{catalog.NormalizeSetNum(*c.SetNum), min(max(*c.Confidence, 0), 1), a.AI.Name(),
			orNil(*c.Evidence)}
	}
	return guesses, nil
}

// SetIdentifier asks Brickognize, and the AI too when Brickognize is unsure, fails or finds nothing.
type SetIdentifier struct {
	Brickognize *BrickognizeSets
	AI          *AISets // nil: off
	Threshold   float64
}

// Identify gives the sets of the catalog the photos may show, and which services answered or failed.
func (s *SetIdentifier) Identify(ctx context.Context, d *sql.DB, paths []string) (SetResult, error) {
	result := SetResult{Candidates: []SetCandidate{}, Sources: []string{}, Errors: []string{}}
	collect := func(name string, guesses []SetGuess, err error) ([]SetGuess, error) {
		if failed, ok := errorOf(err); ok {
			result.Errors = append(result.Errors, failed.Message)
			return nil, nil
		}
		if err == nil {
			result.Sources = append(result.Sources, name)
		}
		return guesses, err
	}
	guesses, err := s.Brickognize.Identify(ctx, paths)
	found, err := collect("brickognize", guesses, err)
	if err != nil {
		return result, err
	}
	known, err := mergeKnown(ctx, d, found)
	if err != nil {
		return result, err
	}
	if s.AI != nil && (len(known) == 0 || known[0].Score < s.Threshold) {
		guesses, err = s.AI.Identify(ctx, paths)
		more, err := collect(s.AI.AI.Name(), guesses, err)
		if err != nil {
			return result, err
		}
		found = append(found, more...)
		slices.SortStableFunc(found, func(a, b SetGuess) int { return cmp.Compare(b.Score, a.Score) })
		if known, err = mergeKnown(ctx, d, found); err != nil {
			return result, err
		}
	}
	result.Candidates = known
	return result, nil
}

// mergeKnown gives one entry per set in the catalog, in the guesses' order; unknown set numbers are dropped.
func mergeKnown(ctx context.Context, d *sql.DB, guesses []SetGuess) ([]SetCandidate, error) {
	merged := []SetCandidate{}
	at := map[string]int{}
	for _, guess := range guesses {
		if i, ok := at[guess.SetNum]; ok {
			merged[i].Sources = append(merged[i].Sources, guess.Source)
			merged[i].Evidence = cmp.Or(merged[i].Evidence, guess.Evidence)
			continue
		}
		set, err := catalog.GetSet(ctx, d, guess.SetNum)
		if err != nil {
			return nil, err
		}
		if set == nil {
			continue
		}
		at[guess.SetNum] = len(merged)
		merged = append(merged, SetCandidate{Set: *set, Score: guess.Score, Sources: []string{guess.Source},
			Evidence: guess.Evidence})
	}
	return merged, nil
}

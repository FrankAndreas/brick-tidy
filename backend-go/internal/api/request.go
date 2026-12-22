package api

// What FastAPI did with a request before a route saw it: ids in the path, query parameters and JSON bodies. The
// statuses are Python's; the 422 texts are our own.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxBody is far more than any JSON the page sends. Python has no limit.
const maxBody = 1 << 20

// integer as Pydantic reads one from a string: "1_000" and "1.0" too.
var integer = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*(\.0+)?$`)

// errTooLarge is a number SQLite can't hold, which Python answers with a 500.
var errTooLarge = errors.New("integer does not fit in 64 bits")

// pathID reads the id in the path. It answers 422 for what isn't an integer and 500 for one beyond 64 bits.
func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	text := strings.TrimSpace(r.PathValue(name))
	if !integer.MatchString(text) {
		writeDetail(w, http.StatusUnprocessableEntity, name+": Input should be a valid integer")
		return 0, false
	}
	text, _, _ = strings.Cut(strings.ReplaceAll(text, "_", ""), ".")
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		fail(w, r, errTooLarge)
		return 0, false
	}
	return id, true
}

// queryParam is the last value of a query parameter, read as Python does: ";" is an ordinary character, a broken "%"
// escape stays as written, and r.URL.Query would drop either.
func queryParam(r *http.Request, name string) (value string, found bool) {
	for pair := range strings.SplitSeq(r.URL.RawQuery, "&") {
		key, raw, _ := strings.Cut(pair, "=")
		if pair != "" && unquote(key) == name {
			value, found = unquote(raw), true
		}
	}
	return value, found
}

func unquote(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '+':
			out = append(out, ' ')
		case s[i] == '%' && i+2 < len(s):
			if b, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(b))
				i += 2
				continue
			}
			out = append(out, '%')
		default:
			out = append(out, s[i])
		}
	}
	return strings.ToValidUTF8(string(out), "\ufffd")
}

// body is a JSON object being read field by field. It collects the first thing wrong with it.
type body struct {
	fields  map[string]json.RawMessage
	invalid string // answered with 422
	tooBig  bool   // an integer beyond 64 bits: 500, once everything else is fine
}

// readBody reads the request's JSON object, or answers why it can't. A map, not a struct: encoding/json would take
// "SET_NUM" for "set_num".
func readBody(w http.ResponseWriter, r *http.Request) (*body, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeDetail(w, http.StatusRequestEntityTooLarge, "Request body too large")
		return nil, false
	case err != nil:
		writeDetail(w, http.StatusBadRequest, "There was an error parsing the body")
		return nil, false
	case len(data) == 0:
		writeDetail(w, http.StatusUnprocessableEntity, "body: Field required")
		return nil, false
	}
	mediaType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	kind, subtype, _ := strings.Cut(strings.ToLower(strings.TrimSpace(mediaType)), "/")
	isJSON := kind == "application" && (subtype == "json" || strings.HasSuffix(subtype, "+json"))
	if isJSON && !utf8.Valid(data) {
		writeDetail(w, http.StatusBadRequest, "There was an error parsing the body")
		return nil, false
	}
	b := &body{}
	if !isJSON || json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &b.fields) != nil || b.fields == nil {
		writeDetail(w, http.StatusUnprocessableEntity, "body: Input should be a JSON object, sent as application/json")
		return nil, false
	}
	return b, true
}

func (b *body) reject(name, why string) {
	if b.invalid == "" {
		b.invalid = name + ": " + why
	}
}

// text is a required string of at least one character.
func (b *body) text(name string) string {
	s := b.optionalText(name)
	if s == nil {
		if _, given := b.fields[name]; !given {
			b.reject(name, "Field required")
		}
		b.reject(name, "Input should be a valid string")
		return ""
	}
	if *s == "" {
		b.reject(name, "String should have at least 1 character")
	}
	return *s
}

// optionalText is a string, nil if it is missing or null.
func (b *body) optionalText(name string) *string {
	var s *string
	if raw, ok := b.fields[name]; ok && json.Unmarshal(raw, &s) != nil {
		b.reject(name, "Input should be a valid string")
	}
	return s
}

// number is an integer, which may be written as 2.0 or 2e1; fallback when the field is missing, nil for a field that
// is required. A string or a boolean is refused (Python takes both).
func (b *body) number(name string, fallback *int64) int64 {
	raw, ok := b.fields[name]
	if !ok {
		if fallback == nil {
			b.reject(name, "Field required")
			return 0
		}
		return *fallback
	}
	text := string(raw)
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		return n
	} else if errors.Is(err, strconv.ErrRange) {
		b.tooBig = true
		return n // the nearest int64, so that the sign can still be checked
	}
	// ParseFloat takes more than JSON numbers ("inf"), but raw is JSON: a string starts with a quote
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || f != math.Trunc(f) || f < math.MinInt64 || f >= math.MaxInt64 {
		b.reject(name, "Input should be a valid integer")
		return 0
	}
	return int64(f)
}

// ok answers 422 if a field was wrong. tooBig is left to the route: Python notices it only when it stores the value.
func (b *body) ok(w http.ResponseWriter) bool {
	if b.invalid != "" {
		writeDetail(w, http.StatusUnprocessableEntity, b.invalid)
	}
	return b.invalid == ""
}

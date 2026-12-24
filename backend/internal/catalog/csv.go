package catalog

import (
	"bufio"
	"errors"
	"io"
)

// Python's limit of one field, in characters. It also keeps a quote that never closes from taking the rest of the
// file, and the memory, as one field.
const fieldLimit = 131072

// The states of Python's csv reader (Modules/_csv.c) for its default dialect.
const (
	startRecord = iota
	startField
	inField
	inQuotedField
	quoteInQuotedField
	eatLineEnd
)

// csvReader splits a file into records as Python's csv.reader does with a file opened with newline="": encoding/csv
// differs on a line break inside quotes, on stray quotes and on the size of a field.
type csvReader struct {
	in    *bufio.Reader
	state int
	field []byte
	chars int
	row   []string
}

func newCSVReader(in *bufio.Reader) *csvReader { return &csvReader{in: in} }

// read returns the next record, empty for a blank line, or io.EOF. The slice is used again by the next call.
func (r *csvReader) read() ([]string, error) {
	r.row, r.state = r.row[:0], startRecord
	for {
		c, err := r.in.ReadByte()
		if err == io.EOF {
			// The last line has no line break
			if r.state == startRecord {
				return nil, io.EOF
			}
			if r.state != eatLineEnd {
				r.save()
			}
			return r.row, nil
		}
		if err != nil {
			return nil, err
		}
		if err := r.take(c); err != nil {
			return nil, err
		}
		// A line ends after "\n", "\r\n" or a "\r" alone
		if c == '\r' {
			if next, err := r.in.Peek(1); err == nil && next[0] == '\n' {
				continue
			}
		}
		if c == '\n' || c == '\r' {
			r.endLine()
			if r.state == startRecord {
				return r.row, nil
			}
		}
	}
}

func (r *csvReader) take(c byte) error {
	newline := c == '\n' || c == '\r'
	switch r.state {
	case startRecord:
		if newline {
			r.state = eatLineEnd
			return nil
		}
		r.state = startField
		return r.take(c)
	case startField:
		switch {
		case newline:
			r.save()
			r.state = eatLineEnd
		case c == '"':
			r.state = inQuotedField
		case c == ',':
			r.save()
		default:
			r.state = inField
			return r.add(c)
		}
	case inField:
		switch {
		case newline:
			r.save()
			r.state = eatLineEnd
		case c == ',':
			r.save()
			r.state = startField
		default:
			return r.add(c)
		}
	case inQuotedField:
		if c == '"' {
			r.state = quoteInQuotedField
			return nil
		}
		return r.add(c)
	case quoteInQuotedField:
		switch {
		case c == '"': // "" is one quote
			r.state = inQuotedField
			return r.add(c)
		case c == ',':
			r.save()
			r.state = startField
		case newline:
			r.save()
			r.state = eatLineEnd
		default:
			r.state = inField
			return r.add(c)
		}
	case eatLineEnd:
		if !newline {
			return errors.New("new-line character seen in unquoted field")
		}
	}
	return nil
}

// endLine is what Python does at the end of a line: a quoted field goes on, everything else is finished.
func (r *csvReader) endLine() {
	switch r.state {
	case eatLineEnd:
		r.state = startRecord
	case startField, inField, quoteInQuotedField:
		r.save()
		r.state = startRecord
	}
}

func (r *csvReader) add(c byte) error {
	if c&0xC0 != 0x80 { // the first byte of a character
		if r.chars == fieldLimit {
			return errors.New("field larger than field limit (131072)")
		}
		r.chars++
	}
	r.field = append(r.field, c)
	return nil
}

func (r *csvReader) save() {
	r.row = append(r.row, string(r.field))
	r.field, r.chars = r.field[:0], 0
}

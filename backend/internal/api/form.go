package api

// Multipart forms, as FastAPI read them (with Starlette and python-multipart). Files are written to disk as they arrive.

import (
	"bufio"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
)

const (
	// Starlette's limits
	maxParts     = 1000
	maxTextField = 1 << 20
)

// formPart is one part of a form: a text field, or a file.
type formPart struct {
	name     string
	isFile   bool
	filename string // as the client wrote it
	text     string
	path     string // the file on disk; empty if it wasn't kept
	size     int64
}

// emptyInput is what a browser sends for a file input without a file.
func (p formPart) emptyInput() bool { return p.isFile && p.filename == "" && p.size == 0 }

// receivedBody keeps the request body's own error, so that a body that didn't arrive isn't taken for a form that ends early.
type receivedBody struct {
	io.Reader
	err error
}

func (b *receivedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

// readForm reads a multipart form. keep opens the file a file part is written to, nil to drop its content. A request
// that is no multipart form has no parts. It answers for itself, and ok is false, when the form can't be read; the files
// written so far are the caller's to remove, whatever it returns.
func readForm(w http.ResponseWriter, r *http.Request, keep func(formPart) (*os.File, error)) (parts []formPart, ok bool) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, true // the routes answer that their file is missing
	}
	if params["boundary"] == "" {
		writeDetail(w, http.StatusBadRequest, "Missing boundary in multipart.")
		return nil, false
	}
	body := &receivedBody{Reader: r.Body}
	buffered := bufio.NewReader(body)
	// python-multipart refuses a body that doesn't begin with the boundary, empty lines aside
	for {
		b, err := buffered.Peek(1)
		if err != nil || b[0] != '\r' && b[0] != '\n' {
			break
		}
		_, _ = buffered.Discard(1)
	}
	start, _ := buffered.Peek(len(params["boundary"]) + 2)
	if len(start) > 0 && !strings.HasPrefix("--"+params["boundary"], string(start)) {
		writeDetail(w, http.StatusBadRequest, "Invalid multipart data.")
		return nil, false
	}
	// arrived: the whole body is here, which a client that left in the middle never gets to
	arrived := func() bool {
		_, _ = io.Copy(io.Discard, buffered)
		if body.err != nil {
			writeDetail(w, http.StatusBadRequest, "There was an error parsing the body")
			return false
		}
		return true
	}
	reader := multipart.NewReader(buffered, params["boundary"])
	for count := 0; ; count++ {
		next, err := reader.NextRawPart()
		if err != nil {
			// The end, or a form that stops in the middle: the parts that are complete count
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || body.err != nil {
				return parts, arrived()
			}
			writeDetail(w, http.StatusBadRequest, "Invalid multipart data.")
			return parts, false
		}
		if count >= maxParts {
			writeDetail(w, http.StatusBadRequest, "Too many fields. Maximum number of fields is 1000.")
			return parts, false
		}
		part, complete, err := readPart(next, keep)
		switch {
		case errors.Is(err, errPartTooLarge):
			writeDetail(w, http.StatusBadRequest, "Part exceeded maximum size of 1024KB.")
			return parts, false
		case err != nil:
			fail(w, r, err)
			return parts, false
		case !complete:
			return parts, arrived()
		case part.name != "":
			parts = append(parts, part)
		}
	}
}

var errPartTooLarge = errors.New("part too large")

// readPart reads one part; complete is false when the body ends before the part does. Errors are ours (the disk) or
// errPartTooLarge.
func readPart(next *multipart.Part, keep func(formPart) (*os.File, error)) (part formPart, complete bool, err error) {
	_, params, parseErr := mime.ParseMediaType(next.Header.Get("Content-Disposition"))
	if parseErr != nil {
		params = nil
	}
	part.name = params["name"]
	// next.FileName() would drop the folders and can't tell an empty name from none
	part.filename, part.isFile = params["filename"]
	if !part.isFile {
		data, err := io.ReadAll(io.LimitReader(next, maxTextField+1))
		if len(data) > maxTextField {
			return part, false, errPartTooLarge
		}
		part.text = strings.ToValidUTF8(string(data), "\ufffd")
		return part, err == nil, nil
	}
	var file *os.File
	if part.name != "" {
		if file, err = keep(part); err != nil {
			return part, false, err
		}
	}
	if file != nil {
		part.path = file.Name()
		defer func() { err = errors.Join(err, file.Close()) }()
	}
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := next.Read(buffer)
		part.size += int64(n)
		if file != nil {
			if _, err := file.Write(buffer[:n]); err != nil {
				return part, false, err
			}
		}
		if readErr != nil {
			return part, readErr == io.EOF, nil
		}
	}
}

// suffixOf is Path(filename).suffix.lower(), ".jpg" for none.
func suffixOf(filename string) string {
	name := ""
	for segment := range strings.SplitSeq(filename, "/") {
		if segment != "" && segment != "." {
			name = segment
		}
	}
	name = strings.TrimLeft(name, ".")
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return strings.ToLower(name[i:])
	}
	return ".jpg"
}

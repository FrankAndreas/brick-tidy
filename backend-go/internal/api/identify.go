package api

// Set identification from photos: the route of api/catalog.py.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/frankandreas/brick-tidy/backend-go/internal/memtrim"
	"github.com/frankandreas/brick-tidy/backend-go/internal/vision"
)

const maxIdentifyPhotos = 3

// identifySet suggests sets from 1-3 photos of a build, box or instructions. The photos are not kept.
func (s *Server) identifySet(w http.ResponseWriter, r *http.Request) {
	defer memtrim.Soon()
	dir, err := os.MkdirTemp("", "identify-*")
	if err != nil {
		fail(w, r, err)
		return
	}
	defer os.RemoveAll(dir)
	kept := 0
	parts, ok := readForm(w, r, func(p formPart) (*os.File, error) {
		// one more than allowed tells that there are too many
		if p.name != "files" || kept > maxIdentifyPhotos {
			return nil, nil
		}
		f, err := os.CreateTemp(dir, "upload-*")
		if err != nil {
			return nil, err
		}
		if p.filename != "" { // an empty input doesn't count
			kept++
		}
		return f, nil
	})
	if !ok {
		return
	}
	var files []formPart
	for _, p := range parts {
		switch {
		case p.name != "files" || p.emptyInput():
		case !p.isFile:
			writeDetail(w, http.StatusUnprocessableEntity, "files: Expected UploadFile")
			return
		default:
			files = append(files, p)
		}
	}
	switch {
	case len(files) == 0:
		writeDetail(w, http.StatusUnprocessableEntity, "files: Field required")
		return
	case len(files) > maxIdentifyPhotos:
		writeDetail(w, http.StatusUnprocessableEntity, "Send at most "+strconv.Itoa(maxIdentifyPhotos)+" photos")
		return
	}
	paths := make([]string, len(files))
	for i, p := range files {
		paths[i] = filepath.Join(dir, strconv.Itoa(i)+suffixOf(p.filename))
		if err := os.Rename(p.path, paths[i]); err != nil {
			fail(w, r, err)
			return
		}
	}
	// The photos are here: the work is finished even if the phone leaves
	result, err := s.Sets.Identify(context.WithoutCancel(r.Context()), s.DB, paths)
	switch {
	case errors.Is(err, vision.ErrUnreadable):
		writeDetail(w, http.StatusUnsupportedMediaType, err.Error())
	case err != nil:
		fail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

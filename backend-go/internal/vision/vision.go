// Package vision runs the picture steps on OpenCV, as backend/app/services/{detector,colors,ai}.py do: find the bricks
// in a photo, measure a brick's color, rank catalog colors and prepare a photo for the AI. The C++ bridge (bridge.cpp)
// does whole operations on a statically linked OpenCV of the version Python uses.
//
// One picture is processed at a time (a decoded phone photo takes tens of MiB); the others wait for the slot.
package vision

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// MatchDistance: a catalog color this close to the measured one counts as a possible match. Tested on catalog renders
// under varied light: 98% of true colors are within it.
const MatchDistance = 20.0

const (
	closeUpArea  = 0.25 // a single blob this large means one brick fills the photo
	mergeOverlap = 0.3  // boxes overlapping this much of the smaller one are merged
)

// ErrUnreadable: the file is no picture that can be read. The error returned is "Cannot read image <file name>".
var ErrUnreadable = errors.New("Cannot read image")

func unreadable(path string) error { return fmt.Errorf("%w %s", ErrUnreadable, filepath.Base(path)) }

// slot holds the one picture being processed.
var slot = make(chan struct{}, 1)

// enter waits for the slot; the returned function frees it.
func enter(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readable reports whether the file starts like a JPEG, PNG or WebP picture. OpenCV reads by content whatever the name
// says, and the other formats are not accepted.
func readable(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, 12)
	n, _ := io.ReadFull(file, head)
	head = head[:n]
	return bytes.HasPrefix(head, []byte("\xff\xd8\xff")) ||
		bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")) ||
		(len(head) == 12 && string(head[:4]) == "RIFF" && string(head[8:]) == "WEBP")
}

// Box is a rectangle in a picture's pixels.
type Box struct{ X, Y, W, H int }

// Crop is the picture of one brick.
type Crop struct {
	Path string
	BBox *Box // nil: the crop is the whole photo
}

// Detect gives one crop per brick, ordered in reading order (rows, then left to right), and writes the crops to cropsDir.
//
// It falls back to the whole photo when nothing, or one brick filling the frame, is found, so close-ups of a single brick
// work too.
func Detect(ctx context.Context, photoPath, cropsDir string) ([]Crop, error) {
	leave, err := enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()

	if !readable(photoPath) {
		return nil, unreadable(photoPath)
	}
	p, err := openPhoto(photoPath)
	if err != nil {
		return nil, err
	}
	defer p.close()

	boxes := MergeOverlapping(p.boxes)
	closeUp := len(boxes) == 1 && float64(boxes[0].W*boxes[0].H) > closeUpArea*float64(p.workArea)
	if len(boxes) == 0 || closeUp {
		return []Crop{{Path: photoPath}}, nil
	}

	band := max(p.workHeight/8, 1)
	slices.SortStableFunc(boxes, func(a, b Box) int {
		return cmp.Or(cmp.Compare((a.Y+a.H/2)/band, (b.Y+b.H/2)/band), cmp.Compare(a.X, b.X))
	})

	if err := os.MkdirAll(cropsDir, 0o755); err != nil {
		return nil, err
	}
	name := filepath.Base(photoPath)
	stem := cmp.Or(strings.TrimSuffix(name, filepath.Ext(name)), name)
	full := func(v int) int { return int(math.RoundToEven(float64(v) / p.scale)) }
	crops := make([]Crop, 0, len(boxes))
	for i, b := range boxes {
		bbox := Box{full(b.X), full(b.Y), full(b.W), full(b.H)}
		path := filepath.Join(cropsDir, fmt.Sprintf("%s_%02d.jpg", stem, i))
		if err := p.writeCrop(bbox, path); err != nil {
			return nil, err
		}
		crops = append(crops, Crop{Path: path, BBox: &bbox})
	}
	return crops, nil
}

// MergeOverlapping merges boxes covering much of each other: one brick split into two blobs.
func MergeOverlapping(boxes []Box) []Box {
	boxes = slices.Clone(boxes)
	for {
		i, j, ok := overlapping(boxes)
		if !ok {
			return boxes
		}
		a, b := boxes[i], boxes[j]
		x, y := min(a.X, b.X), min(a.Y, b.Y)
		boxes[i] = Box{x, y, max(a.X+a.W, b.X+b.W) - x, max(a.Y+a.H, b.Y+b.H) - y}
		boxes = slices.Delete(boxes, j, j+1)
	}
}

// overlapping is the first pair of boxes to merge.
func overlapping(boxes []Box) (int, int, bool) {
	for i, a := range boxes {
		for j := i + 1; j < len(boxes); j++ {
			b := boxes[j]
			ix := min(a.X+a.W, b.X+b.W) - max(a.X, b.X)
			iy := min(a.Y+a.H, b.Y+b.H) - max(a.Y, b.Y)
			if ix > 0 && iy > 0 && float64(ix*iy) >= mergeOverlap*float64(min(a.W*a.H, b.W*b.H)) {
				return i, j, true
			}
		}
	}
	return 0, 0, false
}

// MeasureColor gives the brick's typical color as "RRGGBB", or "" without a brick or a readable picture.
//
// The brick is segmented like in detection; highlights and deep shadows are ignored. If the surrounding surface is close
// to gray, it is used to correct the white balance.
func MeasureColor(ctx context.Context, path string) (string, error) {
	leave, err := enter(ctx)
	if err != nil {
		return "", err
	}
	defer leave()
	if !readable(path) {
		return "", nil
	}
	return measureColor(path)
}

// AIJPEG gives the photo as a JPEG with its longest side at most 1568 pixels and without metadata (GPS), so phone photos
// stay small when they leave the house.
func AIJPEG(ctx context.Context, path string) ([]byte, error) {
	leave, err := enter(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	if !readable(path) {
		return nil, unreadable(path)
	}
	return aiJPEG(path)
}

// ColorDistance is the CIE94 color difference of two "RRGGBB" colors, with the catalog color as reference; NaN if one is
// no color.
//
// Photos wash out saturated colors, and CIE94 tolerates chroma differences more as chroma grows; lightness is
// down-weighted (textile weighting).
func ColorDistance(measured, catalog string) float64 {
	m, mok := parseColor(measured)
	c, cok := parseColor(catalog)
	if !mok || !cok {
		return math.NaN()
	}
	return colorDistance(m, c)
}

func parseColor(s string) (rgb [3]int, ok bool) {
	if len(s) < 6 {
		return rgb, false
	}
	for i := range rgb {
		v, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return rgb, false
		}
		rgb[i] = int(v)
	}
	return rgb, true
}

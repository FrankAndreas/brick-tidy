package vision

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/testimg"
)

// The same release as Python's wheel (opencv-python-headless 5.1.0.95 is OpenCV 5.1.0): an update there needs one in the
// Dockerfile.
func TestOpenCVIsPythonsVersion(t *testing.T) {
	requirements := string(readFile(t, "../../../backend/requirements.txt"))
	if want := "opencv-python-headless==" + Version() + "."; !strings.Contains(requirements, want) {
		t.Errorf("OpenCV %s here, but backend/requirements.txt has no %s*", Version(), want)
	}
}

// Without IPP, whose download may fail, OpenCV builds all the same, but some steps then run other code than Python's.
func TestOpenCVHasIPPAsPythons(t *testing.T) {
	if !regexp.MustCompile(`Intel IPP:\s+\d`).MatchString(BuildInformation()) {
		t.Error("OpenCV was built without IPP")
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCutOffJPEGBehavesAsInPython(t *testing.T) {
	// The upper brick is in the half that arrived. OpenCV (the same libjpeg-turbo as Python's) reads such a file, the
	// missing part gray, and that gray band counts as a second "brick". Python gives the same two boxes and colors for this
	// very file (checked by hand); scripts/compare-vision.sh compares more cut-off photos.
	bricks := []testimg.Brick{
		{X: 300, Y: 150, W: 240, H: 120, Color: testimg.Red},
		{X: 700, Y: 900, W: 240, H: 120, Color: testimg.Blue},
	}
	whole := readFile(t, photo(t, "p.jpg", bricks, testimg.Options{}))
	path := writeFile(t, "cut.jpg", whole[:len(whole)/2])

	_, crops := detect(t, path)
	for _, crop := range crops {
		if _, err := MeasureColor(context.Background(), crop.Path); err != nil {
			t.Error(err)
		}
	}
	if _, err := AIJPEG(context.Background(), path); err != nil {
		t.Error(err)
	}
	if len(crops) != 2 || !overlaps(crops[0].BBox, bricks[0]) || crops[1].BBox.X != 0 || crops[1].BBox.W != 1600 {
		t.Fatalf("crops %+v, want the upper brick and the gray band", crops)
	}

	// cut off within the header: unreadable, as in Python
	stump := writeFile(t, "stump.jpg", whole[:100])
	if _, err := Detect(context.Background(), stump, t.TempDir()); !errors.Is(err, ErrUnreadable) {
		t.Errorf("error %v", err)
	}
}

func TestOnlyJPEGPNGAndWebPAreRead(t *testing.T) {
	var buf bytes.Buffer
	if err := gif.Encode(&buf, image.NewPaletted(image.Rect(0, 0, 64, 64), palette.Plan9), nil); err != nil {
		t.Fatal(err)
	}
	path := writeFile(t, "gif.jpg", buf.Bytes())
	if _, err := Detect(context.Background(), path, t.TempDir()); !errors.Is(err, ErrUnreadable) {
		t.Errorf("Detect: %v", err)
	}
	if color := measure(t, path); color != "" {
		t.Errorf("MeasureColor: %q", color)
	}
	if _, err := AIJPEG(context.Background(), path); !errors.Is(err, ErrUnreadable) {
		t.Errorf("AIJPEG: %v", err)
	}

	buf.Reset()
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	if _, err := AIJPEG(context.Background(), writeFile(t, "png.jpg", buf.Bytes())); err != nil {
		t.Errorf("a PNG: %v", err)
	}
}

// withGPS puts an EXIF block with a GPS position (orientation 1) behind the JPEG's start marker.
func withGPS(data []byte) []byte {
	le := binary.LittleEndian
	tiff := []byte("II*\x00")
	tiff = le.AppendUint32(tiff, 8)
	entry := func(tag, kind uint16, count, value uint32) {
		tiff = le.AppendUint16(tiff, tag)
		tiff = le.AppendUint16(tiff, kind)
		tiff = le.AppendUint32(tiff, count)
		tiff = le.AppendUint32(tiff, value)
	}
	tiff = le.AppendUint16(tiff, 2)
	entry(0x0112, 3, 1, 1)  // orientation
	entry(0x8825, 4, 1, 38) // GPS directory, right behind this one
	tiff = le.AppendUint32(tiff, 0)
	tiff = le.AppendUint16(tiff, 1)
	entry(0x0001, 2, 2, 'N') // latitude reference
	tiff = le.AppendUint32(tiff, 0)

	body := append([]byte("Exif\x00\x00"), tiff...)
	out := append([]byte{}, data[:2]...)
	out = append(out, 0xFF, 0xE1)
	out = binary.BigEndian.AppendUint16(out, uint16(len(body)+2))
	out = append(out, body...)
	return append(out, data[2:]...)
}

func TestAIJPEGShrinksAndDropsMetadata(t *testing.T) {
	bricks := []testimg.Brick{{X: 500, Y: 500, W: 600, H: 300, Color: testimg.Red}}
	original := photo(t, "p.jpg", bricks, testimg.Options{Height: 3000, Width: 4000})
	path := writeFile(t, "gps.jpg", withGPS(readFile(t, original)))
	if !bytes.Contains(readFile(t, path), []byte("Exif")) {
		t.Fatal("the test photo has no EXIF block")
	}

	data, err := AIJPEG(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if config.Width != 1568 || config.Height != 1176 {
		t.Errorf("%dx%d, want 1568x1176", config.Width, config.Height)
	}
	if bytes.Contains(data, []byte("Exif")) {
		t.Error("the EXIF block is still there")
	}
}

func TestWaitingForTheSlotEndsWithTheContext(t *testing.T) {
	slot <- struct{}{}
	defer func() { <-slot }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := Detect(ctx, "p.jpg", "crops"); !errors.Is(err, context.Canceled) {
		t.Errorf("Detect: %v", err)
	}
	if _, err := MeasureColor(ctx, "p.jpg"); !errors.Is(err, context.Canceled) {
		t.Errorf("MeasureColor: %v", err)
	}
	if _, err := AIJPEG(ctx, "p.jpg"); !errors.Is(err, context.Canceled) {
		t.Errorf("AIJPEG: %v", err)
	}
}

func TestColorDistanceOfSomethingThatIsNoColor(t *testing.T) {
	for _, bad := range []string{"", "C91A0", "XX1A09"} {
		if d := ColorDistance(bad, "C91A09"); !math.IsNaN(d) {
			t.Errorf("%q: %v", bad, d)
		}
	}
}

package vision

import (
	"cmp"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/testimg"
)

func abs(v int) int { return max(v, -v) }

func overlaps(b *Box, r testimg.Brick) bool {
	const tolerance = 40
	return b != nil && abs(b.X-r.X) <= tolerance && abs(b.Y-r.Y) <= tolerance &&
		abs((b.X+b.W)-(r.X+r.W)) <= tolerance && abs((b.Y+b.H)-(r.Y+r.H)) <= tolerance
}

func photo(t *testing.T, name string, bricks []testimg.Brick, opts testimg.Options) string {
	t.Helper()
	return testimg.MakePhoto(t, filepath.Join(t.TempDir(), name), bricks, opts)
}

func detect(t *testing.T, path string) (string, []Crop) {
	t.Helper()
	cropsDir := filepath.Join(filepath.Dir(path), "crops")
	crops, err := Detect(context.Background(), path, cropsDir)
	if err != nil {
		t.Fatal(err)
	}
	return cropsDir, crops
}

func TestDetectsEachBrickAndWritesCrops(t *testing.T) {
	bricks := []testimg.Brick{
		{X: 100, Y: 150, W: 240, H: 120, Color: testimg.Red},
		{X: 700, Y: 200, W: 120, H: 120, Color: testimg.Blue},
		{X: 300, Y: 700, W: 360, H: 120, Color: testimg.Yellow},
		{X: 1200, Y: 800, W: 120, H: 240, Color: testimg.DarkGray},
	}
	cropsDir, crops := detect(t, photo(t, "photo.jpg", bricks, testimg.Options{}))

	if len(crops) != 4 {
		t.Fatalf("%d crops, want 4", len(crops))
	}
	for _, brick := range bricks {
		if !slices.ContainsFunc(crops, func(c Crop) bool { return overlaps(c.BBox, brick) }) {
			t.Errorf("no crop for %+v", brick)
		}
	}
	for _, crop := range crops {
		if filepath.Dir(crop.Path) != cropsDir {
			t.Errorf("crop %s is not in %s", crop.Path, cropsDir)
		}
		file, err := os.Open(crop.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		image, err := jpeg.DecodeConfig(file)
		if err != nil {
			t.Fatal(err)
		}
		// crops are padded around the brick, cut from the full-resolution photo
		if image.Height < crop.BBox.H || image.Width < crop.BBox.W {
			t.Errorf("crop %dx%d is smaller than its box %+v", image.Width, image.Height, *crop.BBox)
		}
	}
}

func TestCropsAreOrderedTopToBottomLeftToRight(t *testing.T) {
	bricks := []testimg.Brick{
		{X: 900, Y: 900, W: 150, H: 150, Color: testimg.Red},
		{X: 100, Y: 100, W: 150, H: 150, Color: testimg.Blue},
		{X: 900, Y: 100, W: 150, H: 150, Color: testimg.Yellow},
	}
	_, crops := detect(t, photo(t, "p.jpg", bricks, testimg.Options{}))
	var got [][2]int
	for _, c := range crops {
		got = append(got, [2]int{c.BBox.X, c.BBox.Y})
	}
	want := slices.Clone(got)
	slices.SortStableFunc(want, func(a, b [2]int) int {
		return cmp.Or(cmp.Compare(a[1]/200, b[1]/200), cmp.Compare(a[0], b[0]))
	})
	if !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

func TestIgnoresSpecks(t *testing.T) {
	bricks := []testimg.Brick{
		{X: 400, Y: 400, W: 300, H: 150, Color: testimg.Red},
		{X: 100, Y: 100, W: 6, H: 6, Color: testimg.Blue},
	}
	_, crops := detect(t, photo(t, "p.jpg", bricks, testimg.Options{}))
	if len(crops) != 1 {
		t.Errorf("%d crops, want 1", len(crops))
	}
}

func TestSingleCloseUpBrickFallsBackToWholePhoto(t *testing.T) {
	// A brick filling most of the frame (the MVP "one brick per photo" case).
	path := photo(t, "p.jpg", []testimg.Brick{{X: 20, Y: 20, W: 1560, H: 1160, Color: testimg.Red}}, testimg.Options{})
	_, crops := detect(t, path)
	if len(crops) != 1 || crops[0].Path != path || crops[0].BBox != nil {
		t.Errorf("crops %+v, want the whole photo", crops)
	}
}

func TestEmptyBackgroundFallsBackToWholePhoto(t *testing.T) {
	path := photo(t, "p.jpg", nil, testimg.Options{})
	_, crops := detect(t, path)
	if len(crops) != 1 || crops[0].Path != path {
		t.Errorf("crops %+v, want the whole photo", crops)
	}
}

func TestUnreadableImageRaises(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.jpg")
	if err := os.WriteFile(bad, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Detect(context.Background(), bad, filepath.Join(dir, "crops"))
	if !errors.Is(err, ErrUnreadable) || err.Error() != "Cannot read image bad.jpg" {
		t.Errorf("error %v", err)
	}
}

func TestMergeOverlappingBoxes(t *testing.T) {
	splitBrick := []Box{{100, 100, 100, 50}, {120, 120, 100, 50}}
	neighbours := []Box{{400, 100, 100, 100}, {495, 100, 100, 100}} // barely touching
	got := MergeOverlapping(append(splitBrick, neighbours...))
	slices.SortFunc(got, func(a, b Box) int {
		return cmp.Or(cmp.Compare(a.X, b.X), cmp.Compare(a.Y, b.Y))
	})
	want := []Box{{100, 100, 120, 70}, {400, 100, 100, 100}, {495, 100, 100, 100}}
	if !slices.Equal(got, want) {
		t.Errorf("merged %v, want %v", got, want)
	}
}

// The background's plane needs three points: a smaller picture is refused, not a failure of OpenCV.
func TestAPictureOfOneOrTwoPixelsIsUnreadable(t *testing.T) {
	for size, readable := range map[image.Point]bool{{X: 1, Y: 1}: false, {X: 2, Y: 1}: false, {X: 1, Y: 2}: false,
		{X: 3, Y: 1}: true, {X: 1, Y: 3}: true, {X: 2, Y: 2}: true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "tiny.png")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(png.Encode(f, image.NewGray(image.Rectangle{Max: size})), f.Close()); err != nil {
			t.Fatal(err)
		}
		_, err = Detect(context.Background(), path, filepath.Join(dir, "crops"))
		if readable && err != nil || !readable && !errors.Is(err, ErrUnreadable) {
			t.Errorf("%v: %v", size, err)
		}
	}
}

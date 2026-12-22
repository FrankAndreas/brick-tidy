package vision

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/frankandreas/brick-tidy/backend-go/internal/testimg"
)

func measure(t *testing.T, path string) string {
	t.Helper()
	color, err := MeasureColor(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return color
}

func brickPhoto(t *testing.T, c testimg.Color) string {
	t.Helper()
	return photo(t, "p.jpg", []testimg.Brick{{X: 500, Y: 400, W: 400, H: 250, Color: c}},
		testimg.Options{Height: 1000, Width: 1400})
}

func TestMeasuresBrickColorAndIgnoresBackground(t *testing.T) {
	measured := measure(t, brickPhoto(t, testimg.Blue))
	if d := ColorDistance(measured, "0055BF"); !(d < MatchDistance) { // Rebrickable Blue
		t.Errorf("%q is %v from blue", measured, d)
	}
	if !(ColorDistance(measured, "0055BF") < ColorDistance(measured, "0A3463")) { // not Dark Blue
		t.Errorf("%q is closer to dark blue", measured)
	}
}

func TestNoBrickNoMeasurement(t *testing.T) {
	if color := measure(t, photo(t, "p.jpg", nil, testimg.Options{})); color != "" {
		t.Errorf("measured %q on an empty surface", color)
	}
	bad := filepath.Join(t.TempDir(), "bad.jpg")
	if err := os.WriteFile(bad, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if color := measure(t, bad); color != "" {
		t.Errorf("measured %q in a broken file", color)
	}
}

func TestWashedOutRedIsCloserToRedThanDarkRed(t *testing.T) {
	// Measured on a photo of a red plate: right lightness, lower saturation.
	if !(ColorDistance("BD2C2E", "C91A09") < ColorDistance("BD2C2E", "720E0F")) {
		t.Error("washed out red is closer to dark red")
	}
}

func TestColorDistanceIsZeroForIdenticalColors(t *testing.T) {
	if d := ColorDistance("C91A09", "C91A09"); d != 0 {
		t.Errorf("distance %v", d)
	}
}

func TestMeasuresRedBrick(t *testing.T) {
	measured := measure(t, brickPhoto(t, testimg.Red))
	if d := ColorDistance(measured, "C91A09"); !(d < 10) {
		t.Errorf("%q is %v from red", measured, d)
	}
}

func TestColorDistanceRoundsAsNumPy(t *testing.T) {
	// Python's value: a scalar ** 2 is pow(), which here differs from x*x in the last bit.
	if d := ColorDistance("8D6AD8", "841B1A"); d != 46.4486083984375 {
		t.Errorf("distance %v", d)
	}
}

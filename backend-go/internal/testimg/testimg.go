// Package testimg makes invented photos of bricks on a plain surface for tests (a port of backend/tests/images.py).
// The noise comes from another random generator than numpy's; everything else is drawn as there.
package testimg

import (
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"math/rand/v2"
	"os"
	"testing"
)

// Color is blue, green, red, as OpenCV orders them.
type Color [3]float64

var (
	Red      = Color{9, 26, 201}
	Blue     = Color{191, 85, 0}
	Yellow   = Color{21, 205, 242}
	DarkGray = Color{85, 89, 99}
)

// Brick is a filled rectangle from (X, Y) to (X+W, Y+H), both inclusive.
type Brick struct {
	X, Y, W, H int
	Color      Color
}

// Options of a photo; a zero field means make_photo's default.
type Options struct {
	Height, Width int     // 1200 x 1600
	Background    Color   // light gray
	Noise         float64 // standard deviation, 6
}

// MakePhoto draws bricks on a slightly noisy, unevenly lit background, writes a JPEG and returns path.
func MakePhoto(t testing.TB, path string, bricks []Brick, opts Options) string {
	t.Helper()
	if opts.Height == 0 {
		opts.Height = 1200
	}
	if opts.Width == 0 {
		opts.Width = 1600
	}
	if opts.Background == (Color{}) {
		opts.Background = Color{225, 228, 230}
	}
	if opts.Noise == 0 {
		opts.Noise = 6
	}

	rng := rand.New(rand.NewPCG(0, 0))
	img := image.NewRGBA(image.Rect(0, 0, opts.Width, opts.Height))
	for y := range opts.Height {
		for x := range opts.Width {
			falloff := 0.92 + 0.08*float64(x)/float64(max(opts.Width-1, 1))
			var bgr [3]uint8
			for c := range bgr {
				v := opts.Background[c]*falloff + rng.NormFloat64()*opts.Noise
				bgr[c] = uint8(math.Max(0, math.Min(255, v)))
			}
			img.SetRGBA(x, y, color.RGBA{bgr[2], bgr[1], bgr[0], 255})
		}
	}
	for _, b := range bricks {
		fill(img, b.X, b.Y, b.X+b.W, b.Y+b.H, b.Color, 1)
		// a darker top face edge, like a real brick
		fill(img, b.X, b.Y, b.X+b.W, b.Y+b.H/6, b.Color, 0.8)
	}

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func fill(img *image.RGBA, x0, y0, x1, y1 int, c Color, shade float64) {
	paint := color.RGBA{uint8(math.RoundToEven(c[2] * shade)), uint8(math.RoundToEven(c[1] * shade)),
		uint8(math.RoundToEven(c[0] * shade)), 255}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			img.SetRGBA(x, y, paint) // ignores pixels outside the image
		}
	}
}

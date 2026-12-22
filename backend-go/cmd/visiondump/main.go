// Command visiondump prints what the picture code finds, as JSON, for scripts/compare-vision.sh. It is not part of the
// image.
//
//	visiondump -photos <dir> -crops <dir>   boxes, colors and file hashes for every photo in the folder
//	visiondump -distances < pairs.json      ColorDistance of [[measured, catalog], ...]
//	visiondump -measure <photo>             memory and time of 5 uploads of one photo
//	visiondump -info                        OpenCV's build information
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/brick-tidy/backend-go/internal/memtrim"
	"github.com/frankandreas/brick-tidy/backend-go/internal/vision"
)

type result struct {
	Error  string    `json:"error,omitempty"`
	Boxes  []*[4]int `json:"boxes"`
	Colors []string  `json:"colors"`
	Crops  []string  `json:"crops"` // SHA-256 of the crop files
	AI     string    `json:"ai"`    // SHA-256 of the photo prepared for the AI
}

func main() {
	photos := flag.String("photos", "", "folder with photos to dump")
	crops := flag.String("crops", "", "folder for the crops")
	distances := flag.Bool("distances", false, "read color pairs from standard input")
	measure := flag.String("measure", "", "photo to measure memory and time with")
	info := flag.Bool("info", false, "print OpenCV's build information")
	threads := flag.Int("threads", 1, "cv::setNumThreads; -1: OpenCV's default")
	flag.Parse()
	vision.SetThreads(*threads)

	var err error
	switch {
	case *info:
		fmt.Println(vision.BuildInformation())
	case *distances:
		err = dumpDistances()
	case *measure != "":
		err = measureUploads(*measure, *crops)
	case *photos != "" && *crops != "":
		err = dumpPhotos(*photos, *crops)
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "visiondump:", err)
		os.Exit(1)
	}
}

func hashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func dumpPhotos(photos, crops string) error {
	entries, err := os.ReadDir(photos)
	if err != nil {
		return err
	}
	ctx := context.Background()
	results := map[string]result{}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(photos, name)
		r := result{Boxes: []*[4]int{}, Colors: []string{}, Crops: []string{}}
		found, err := vision.Detect(ctx, path, filepath.Join(crops, name))
		if err != nil {
			r.Error = err.Error()
			results[name] = r
			continue
		}
		for _, crop := range found {
			var box *[4]int
			if b := crop.BBox; b != nil {
				box = &[4]int{b.X, b.Y, b.W, b.H}
			}
			color, err := vision.MeasureColor(ctx, crop.Path)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			hash, err := hashFile(crop.Path)
			if err != nil {
				return err
			}
			r.Boxes, r.Colors, r.Crops = append(r.Boxes, box), append(r.Colors, color), append(r.Crops, hash)
		}
		jpeg, err := vision.AIJPEG(ctx, path)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		r.AI = fmt.Sprintf("%x", sha256.Sum256(jpeg))
		results[name] = r
	}
	return json.NewEncoder(os.Stdout).Encode(results)
}

func dumpDistances() error {
	var pairs [][2]string
	if err := json.NewDecoder(os.Stdin).Decode(&pairs); err != nil {
		return err
	}
	out := make([]float64, len(pairs))
	for i, p := range pairs {
		out[i] = vision.ColorDistance(p[0], p[1])
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

// status reads a value in KiB from /proc/self/status, in MiB.
func status(name string) float64 {
	data, _ := os.ReadFile("/proc/self/status")
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(line, name+":"); ok {
			kib, _ := strconv.ParseFloat(strings.Fields(rest)[0], 64)
			return kib / 1024
		}
	}
	return -1
}

// cgroup reads a byte count of the container's cgroup, in MiB.
func cgroup(name string) float64 {
	data, err := os.ReadFile("/sys/fs/cgroup/" + name)
	if err != nil {
		return -1
	}
	bytes, _ := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
	return bytes / (1 << 20)
}

// measureUploads does 5 times what an upload of the photo does with pictures: detect, then measure each crop.
func measureUploads(photo, crops string) error {
	if crops == "" {
		dir, err := os.MkdirTemp("", "crops")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		crops = dir
	}
	ctx := context.Background()
	var seconds []float64
	bricks := 0
	for range 5 {
		start := time.Now()
		found, err := vision.Detect(ctx, photo, crops)
		if err != nil {
			return err
		}
		for _, crop := range found {
			if _, err := vision.MeasureColor(ctx, crop.Path); err != nil {
				return err
			}
		}
		seconds = append(seconds, time.Since(start).Seconds())
		bricks = len(found)
	}
	after := map[string]float64{"rss": status("VmRSS"), "cgroup": cgroup("memory.current")}
	memtrim.Now()
	time.Sleep(30 * time.Second)
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"bricks":           bricks,
		"threads":          vision.Threads(),
		"seconds":          seconds,
		"peak_rss_mib":     status("VmHWM"),
		"peak_cgroup_mib":  cgroup("memory.peak"),
		"before_trim_mib":  after,
		"after_30s_rss":    status("VmRSS"),
		"after_30s_cgroup": cgroup("memory.current"),
	})
}

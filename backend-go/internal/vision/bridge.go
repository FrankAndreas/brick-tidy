package vision

/*
#cgo CXXFLAGS: -std=c++17 -O2
#cgo pkg-config: --static opencv5
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

func init() {
	// One thread: OpenCV's pool would take memory per thread, and only one picture is processed at a time.
	SetThreads(1)
}

// SetThreads sets the number of threads OpenCV uses (cv::setNumThreads), for measuring; the default here is 1.
func SetThreads(n int) { C.vision_set_threads(C.int(n)) }

// Threads is the number of threads OpenCV uses.
func Threads() int { return int(C.vision_threads()) }

// Version of the linked OpenCV.
func Version() string { return C.GoString(C.vision_version()) }

// BuildInformation is cv::getBuildInformation() of the linked OpenCV.
func BuildInformation() string { return C.GoString(C.vision_build_information()) }

// failure turns the bridge's status into an error, and frees its message.
func failure(status C.int, message *C.char, path string) error {
	if message != nil {
		defer C.free(unsafe.Pointer(message))
	}
	switch status {
	case C.VISION_OK:
		return nil
	case C.VISION_UNREADABLE:
		return unreadable(path)
	default:
		return errors.New("OpenCV: " + C.GoString(message))
	}
}

// picture is a read photo with the boxes of the outlines found in it (in the downscaled picture, not yet merged).
type picture struct {
	handle     *C.vision_photo
	scale      float64
	workHeight int
	workArea   int
	boxes      []Box
}

func openPhoto(path string) (*picture, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var handle *C.vision_photo
	var found C.vision_found
	var message *C.char
	status := C.vision_open(cpath, &handle, &found, &message)
	if err := failure(status, message, path); err != nil {
		return nil, err
	}
	p := &picture{
		handle: handle, scale: float64(found.scale),
		workHeight: int(found.work_height), workArea: int(found.work_area),
	}
	for _, b := range unsafe.Slice(found.boxes, int(found.count)) {
		p.boxes = append(p.boxes, Box{X: int(b.x), Y: int(b.y), W: int(b.w), H: int(b.h)})
	}
	return p, nil
}

func (p *picture) writeCrop(box Box, path string) error {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var message *C.char
	status := C.vision_write_crop(p.handle,
		C.vision_box{x: C.int(box.X), y: C.int(box.Y), w: C.int(box.W), h: C.int(box.H)}, cpath, &message)
	return failure(status, message, path)
}

func (p *picture) close() { C.vision_close(p.handle) }

// measureColor gives "" without a brick or a readable picture.
func measureColor(path string) (string, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var color [7]C.char
	var message *C.char
	status := C.vision_measure_color(cpath, &color[0], &message)
	if status == C.VISION_NOTHING || status == C.VISION_UNREADABLE {
		return "", nil
	}
	if err := failure(status, message, path); err != nil {
		return "", err
	}
	return C.GoString(&color[0]), nil
}

func aiJPEG(path string) ([]byte, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var data *C.uchar
	var size C.size_t
	var message *C.char
	status := C.vision_ai_jpeg(cpath, &data, &size, &message)
	if err := failure(status, message, path); err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(data))
	return C.GoBytes(unsafe.Pointer(data), C.int(size)), nil
}

func colorDistance(measured, catalog [3]int) float64 {
	var m, c [3]C.int
	for i := range m {
		m[i], c[i] = C.int(measured[i]), C.int(catalog[i])
	}
	return float64(C.vision_color_distance(&m[0], &c[0]))
}

// The bridge to OpenCV. Every function catches all C++ exceptions: they never cross into Go. A function returning
// VISION_FAILED sets *error to a message the caller frees.
#ifndef BRICK_TIDY_VISION_BRIDGE_H
#define BRICK_TIDY_VISION_BRIDGE_H

#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

enum {
    VISION_OK = 0,
    VISION_UNREADABLE = 1,  // OpenCV can't read the file
    VISION_NOTHING = 2,     // no brick to measure
    VISION_FAILED = 3
};

typedef struct {
    int x, y, w, h;
} vision_box;

// A photo read for detection: the full picture, and the bricks' outlines' boxes in the downscaled one.
typedef struct vision_photo vision_photo;

typedef struct {
    double scale;                     // of the picture the boxes are in
    int work_height, work_area;       // of that picture
    int count;                        // boxes, not yet merged
    const vision_box *boxes;          // owned by the photo
} vision_found;

int vision_open(const char *path, vision_photo **photo, vision_found *found, char **error);
// Cuts the box (in photo pixels) with a margin and writes it as a JPEG.
int vision_write_crop(vision_photo *photo, vision_box box, const char *path, char **error);
void vision_close(vision_photo *photo);

// color gets "RRGGBB" and a NUL.
int vision_measure_color(const char *path, char color[7], char **error);
// *jpeg is allocated with malloc; the caller frees it.
int vision_ai_jpeg(const char *path, unsigned char **jpeg, size_t *size, char **error);
// measured and catalog are red, green, blue of 0..255; NaN when OpenCV fails.
double vision_color_distance(const int measured[3], const int catalog[3]);

void vision_set_threads(int threads);
int vision_threads(void);
const char *vision_version(void);
const char *vision_build_information(void);

#ifdef __cplusplus
}
#endif
#endif

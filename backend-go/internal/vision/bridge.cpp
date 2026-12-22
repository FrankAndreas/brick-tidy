// The picture steps of backend/app/services/{detector,colors,ai}.py on the same OpenCV. The numpy steps are copied with
// numpy's types (which values are float32 and which float64 decides the rounding), so both find the same pixels.
#include "bridge.h"

#include <algorithm>
#include <cmath>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <limits>
#include <memory>
#include <string>
#include <vector>

#include <opencv2/core.hpp>
#include <opencv2/geometry.hpp>  // contourArea, boundingRect
#include <opencv2/imgcodecs.hpp>
#include <opencv2/imgproc.hpp>

namespace {

// detector.py
constexpr double kWorkSize = 1000;     // longest side, in pixels, used for segmentation
constexpr double kMinArea = 0.0008;    // of the image area; smaller blobs are specks or noise
constexpr float kColorThreshold = 18;  // Lab distance from the background model
constexpr float kLightness = 0.5f;     // shadows and lighting change lightness more than color
constexpr int kEdgeLow = 20, kEdgeHigh = 50;
constexpr double kPadding = 0.15;  // crop margin, as a fraction of the brick's longer side

// colors.py
constexpr double kMeasureSize = 600;
constexpr int kMinPixels = 50;
constexpr double kNeutralSurfaceChroma = 20;
constexpr float kColorLightness = 2;  // CIE94 k_L

// ai.py
constexpr double kMaxImageSide = 1568;

cv::Mat square(int side) { return cv::Mat::ones(side, side, CV_8U); }

cv::Mat morph(const cv::Mat &mask, int operation, int side) {
    cv::Mat out;
    cv::morphologyEx(mask, out, operation, square(side));
    return out;
}

// np.median of float32 values; reorders them.
float median(std::vector<float> &values) {
    const size_t half = values.size() / 2;
    std::nth_element(values.begin(), values.begin() + half, values.end());
    const float upper = values[half];
    if (values.size() % 2 == 1) return upper;
    const float lower = *std::max_element(values.begin(), values.begin() + half);
    return (lower + upper) / 2.0f;
}

// The two neighbours of np.percentile's linear method and the weight between them; reorders values.
struct Neighbours {
    float below, above;
    double gamma;
};

Neighbours neighbours(std::vector<float> &values, double percent) {
    const double index = static_cast<double>(values.size() - 1) * (percent / 100.0);
    size_t below = static_cast<size_t>(std::floor(index));
    size_t above = below + 1;
    if (index >= static_cast<double>(values.size() - 1)) below = above = values.size() - 1;
    std::nth_element(values.begin(), values.begin() + below, values.end());
    const float low = values[below];
    const float high = above == below ? low : *std::min_element(values.begin() + above, values.end());
    return {low, high, index - std::floor(index)};
}

// np.percentile(values, q) with one q given as an int: the result stays float32.
float percentile_float(std::vector<float> &values, double percent) {
    const Neighbours n = neighbours(values, percent);
    const float difference = n.above - n.below;
    if (n.gamma >= 0.5) return n.above - difference * static_cast<float>(1 - n.gamma);
    return n.below + difference * static_cast<float>(n.gamma);
}

// np.percentile(values, [q, ...]): with a list of q the result is float64.
double percentile_double(std::vector<float> &values, double percent) {
    const Neighbours n = neighbours(values, percent);
    const float difference = n.above - n.below;
    if (n.gamma >= 0.5) return n.above - difference * (1 - n.gamma);
    return n.below + difference * n.gamma;
}

// The margin of border_mask: pixels with x or y this close to the edge count as border.
struct Border {
    int height, width, margin;
    Border(int rows, int cols)
        : height(rows), width(cols), margin(std::max(static_cast<int>(std::min(rows, cols) * 0.04), 2)) {}
    bool has(int y, int x) const { return y < margin || y >= height - margin || x < margin || x >= width - margin; }
};

// Fit value = a*x + b*y + c to the image border, ignoring outliers (bricks); returns the plane, CV_32F.
cv::Mat background_plane(const cv::Mat &channel) {
    const Border border(channel.rows, channel.cols);
    std::vector<float> xs, ys, values;
    for (int y = 0; y < channel.rows; y++) {
        const float *row = channel.ptr<float>(y);
        for (int x = 0; x < channel.cols; x++) {
            if (!border.has(y, x)) continue;
            xs.push_back(static_cast<float>(x));
            ys.push_back(static_cast<float>(y));
            values.push_back(row[x]);
        }
    }

    const size_t count = values.size();
    std::vector<unsigned char> keep(count, 1);
    std::vector<float> residual(count), kept;
    float a = 0, b = 0, c = 0;
    for (int round = 0; round < 2; round++) {
        const int rows = static_cast<int>(std::count(keep.begin(), keep.end(), 1));
        cv::Mat design(rows, 3, CV_64F), target(rows, 1, CV_64F), solution;
        for (size_t i = 0, at = 0; i < count; i++) {
            if (!keep[i]) continue;
            double *row = design.ptr<double>(static_cast<int>(at));
            row[0] = xs[i];
            row[1] = ys[i];
            row[2] = 1;
            target.at<double>(static_cast<int>(at)) = values[i];
            at++;
        }
        // np.linalg.lstsq: in double precision, the coefficients returned as float32
        cv::solve(design, target, solution, cv::DECOMP_SVD);
        a = static_cast<float>(solution.at<double>(0));
        b = static_cast<float>(solution.at<double>(1));
        c = static_cast<float>(solution.at<double>(2));

        kept.clear();
        for (size_t i = 0; i < count; i++) {
            residual[i] = std::fabs(values[i] - (a * xs[i] + b * ys[i] + c));
            if (keep[i]) kept.push_back(residual[i]);
        }
        const float mad = median(kept) + 1e-3f;
        const float limit = static_cast<float>(3 * 1.4826) * mad + 2.0f;
        for (size_t i = 0; i < count; i++) keep[i] = residual[i] < limit;
    }

    cv::Mat plane(channel.size(), CV_32F);
    for (int y = 0; y < channel.rows; y++) {
        float *row = plane.ptr<float>(y);
        // float32 coefficients times int64 coordinates: numpy computes this in float64
        for (int x = 0; x < channel.cols; x++) {
            row[x] = static_cast<float>(static_cast<double>(a) * x + static_cast<double>(b) * y + c);
        }
    }
    return plane;
}

// Canny thresholds above the surface's own texture, measured at the image border.
void edge_thresholds(const cv::Mat &gray, double &low, double &high) {
    cv::Mat gx, gy, magnitude;
    cv::Sobel(gray, gx, CV_32F, 1, 0);
    cv::Sobel(gray, gy, CV_32F, 0, 1);
    cv::magnitude(gx, gy, magnitude);
    const Border border(gray.rows, gray.cols);
    std::vector<float> values;
    for (int y = 0; y < magnitude.rows; y++) {
        const float *row = magnitude.ptr<float>(y);
        for (int x = 0; x < magnitude.cols; x++) {
            if (border.has(y, x)) values.push_back(row[x]);
        }
    }
    const float scaled = 1.5f * percentile_float(values, 98);
    // max(EDGE_LOW, ...) and max(EDGE_HIGH, 2.5 * low), in float32 when the texture decides
    if (scaled > kEdgeLow) {
        low = scaled;
        high = std::max(static_cast<float>(kEdgeHigh), 2.5f * scaled);
    } else {
        low = kEdgeLow;
        high = std::max<double>(kEdgeHigh, 2.5 * kEdgeLow);
    }
}

// Pixels that differ in color from the surface, or lie on a brick's outline.
cv::Mat foreground_mask(const cv::Mat &image) {
    cv::Mat blurred;
    cv::GaussianBlur(image, blurred, cv::Size(5, 5), 0);

    cv::Mat color_mask(image.size(), CV_8U);
    {
        cv::Mat lab8, lab;
        cv::cvtColor(blurred, lab8, cv::COLOR_BGR2Lab);
        lab8.convertTo(lab, CV_32F);
        cv::Mat distance_sq = cv::Mat::zeros(lab.size(), CV_32F);
        const float weights[3] = {kLightness, 1.0f, 1.0f};
        for (int channel = 0; channel < 3; channel++) {
            cv::Mat values;
            cv::extractChannel(lab, values, channel);
            const cv::Mat plane = background_plane(values);
            for (int y = 0; y < lab.rows; y++) {
                const float *value = values.ptr<float>(y), *surface = plane.ptr<float>(y);
                float *sum = distance_sq.ptr<float>(y);
                for (int x = 0; x < lab.cols; x++) {
                    const float difference = weights[channel] * (value[x] - surface[x]);
                    sum[x] += difference * difference;
                }
            }
        }
        for (int y = 0; y < lab.rows; y++) {
            const float *sum = distance_sq.ptr<float>(y);
            unsigned char *out = color_mask.ptr<unsigned char>(y);
            for (int x = 0; x < lab.cols; x++) out[x] = std::sqrt(sum[x]) > kColorThreshold ? 255 : 0;
        }
    }
    color_mask = morph(color_mask, cv::MORPH_OPEN, 3);

    cv::Mat gray, edges;
    cv::cvtColor(blurred, gray, cv::COLOR_BGR2GRAY);
    double low = 0, high = 0;
    edge_thresholds(gray, low, high);
    cv::Canny(gray, edges, low, high, 3, true);

    // Bridge the faces, studs and outline pieces of one brick, then fill holes.
    const cv::Mat mask = morph(color_mask | edges, cv::MORPH_CLOSE, 9);
    std::vector<std::vector<cv::Point>> contours;
    cv::findContours(mask, contours, cv::RETR_EXTERNAL, cv::CHAIN_APPROX_SIMPLE);
    cv::Mat filled = cv::Mat::zeros(mask.size(), mask.type());
    if (!contours.empty()) cv::drawContours(filled, contours, -1, cv::Scalar(255), cv::FILLED);
    // Drop thin edge fragments (surface texture, scratches) that did not close up.
    return morph(filled, cv::MORPH_OPEN, 5);
}

std::vector<vision_box> find_bricks(const cv::Mat &image) {
    const cv::Mat mask = foreground_mask(image);
    std::vector<std::vector<cv::Point>> contours;
    cv::findContours(mask, contours, cv::RETR_EXTERNAL, cv::CHAIN_APPROX_SIMPLE);
    const double min_area = kMinArea * image.rows * image.cols;
    std::vector<vision_box> boxes;
    for (const auto &contour : contours) {
        if (cv::contourArea(contour) < min_area) continue;
        const cv::Rect r = cv::boundingRect(contour);
        boxes.push_back({r.x, r.y, r.width, r.height});
    }
    return boxes;
}

// Shrinks the picture so its longest side is at most `side`; `always` also resizes at scale 1 (detector.py does).
double shrink(const cv::Mat &image, cv::Mat &out, double side, bool always) {
    const double scale = std::min(1.0, side / std::max(image.rows, image.cols));
    if (scale < 1.0 || always) {
        cv::resize(image, out, cv::Size(), scale, scale, cv::INTER_AREA);
    } else {
        out = image;
    }
    return scale;
}

cv::Mat largest_blob(const cv::Mat &mask) {
    cv::Mat labels, stats, centroids;
    const int count = cv::connectedComponentsWithStats(mask, labels, stats, centroids);
    if (count <= 1) return cv::Mat::zeros(mask.size(), mask.type());
    int biggest = 1;
    for (int i = 2; i < count; i++) {
        if (stats.at<int>(i, cv::CC_STAT_AREA) > stats.at<int>(biggest, cv::CC_STAT_AREA)) biggest = i;
    }
    return labels == biggest;
}

// One RGB color in 0..1 to CIE Lab with L in 0..100.
cv::Vec3f to_lab(const cv::Vec3f &rgb) {
    const cv::Mat in(1, 1, CV_32FC3, const_cast<float *>(rgb.val));
    cv::Mat out;
    cv::cvtColor(in, out, cv::COLOR_RGB2Lab);
    return out.at<cv::Vec3f>(0, 0);
}

float chroma(const cv::Vec3f &lab) { return std::hypot(lab[1], lab[2]); }

// The brick's typical color; false if no brick is found.
bool measure(const cv::Mat &photo, char color[7]) {
    cv::Mat image;
    shrink(photo, image, kMeasureSize, false);

    cv::Mat brick, surface;
    {
        const cv::Mat mask = largest_blob(foreground_mask(image));
        cv::erode(mask, brick, square(5), cv::Point(-1, -1), 2);
        cv::dilate(mask, surface, square(15));
    }

    cv::Mat rgb8;
    cv::cvtColor(image, rgb8, cv::COLOR_BGR2RGB);
    std::vector<cv::Vec3f> pixels;
    std::vector<float> around[3];
    for (int y = 0; y < rgb8.rows; y++) {
        const cv::Vec3b *row = rgb8.ptr<cv::Vec3b>(y);
        const unsigned char *inside = brick.ptr<unsigned char>(y), *near = surface.ptr<unsigned char>(y);
        for (int x = 0; x < rgb8.cols; x++) {
            const cv::Vec3f value(row[x][0] / 255.0f, row[x][1] / 255.0f, row[x][2] / 255.0f);
            if (inside[x] > 0) pixels.push_back(value);
            if (near[x] == 0) {
                for (int c = 0; c < 3; c++) around[c].push_back(value[c]);
            }
        }
    }
    if (pixels.size() < kMinPixels) return false;

    // A surface close to gray corrects the white balance.
    if (around[0].size() >= kMinPixels) {
        const cv::Vec3f surface_rgb(median(around[0]), median(around[1]), median(around[2]));
        if (chroma(to_lab(surface_rgb)) < kNeutralSurfaceChroma) {
            const float mean = (surface_rgb[0] + surface_rgb[1] + surface_rgb[2]) / 3.0f;
            float factor[3];
            for (int c = 0; c < 3; c++) factor[c] = mean / std::max(surface_rgb[c], 1e-3f);
            for (auto &pixel : pixels) {
                for (int c = 0; c < 3; c++) pixel[c] = std::min(std::max(pixel[c] * factor[c], 0.0f), 1.0f);
            }
        }
    }

    cv::Mat lab;
    cv::cvtColor(cv::Mat(1, static_cast<int>(pixels.size()), CV_32FC3, pixels.data()), lab, cv::COLOR_RGB2Lab);
    const cv::Vec3f *values = lab.ptr<cv::Vec3f>(0);
    std::vector<float> lightness(pixels.size());
    for (size_t i = 0; i < pixels.size(); i++) lightness[i] = values[i][0];
    const double low = percentile_double(lightness, 10), high = percentile_double(lightness, 90);
    std::vector<float> typical_values[3];
    for (size_t i = 0; i < pixels.size(); i++) {
        if (values[i][0] >= low && values[i][0] <= high) {
            for (int c = 0; c < 3; c++) typical_values[c].push_back(values[i][c]);
        }
    }
    if (typical_values[0].empty()) return false;

    cv::Vec3f typical(median(typical_values[0]), median(typical_values[1]), median(typical_values[2]));
    cv::Mat out;
    cv::cvtColor(cv::Mat(1, 1, CV_32FC3, typical.val), out, cv::COLOR_Lab2RGB);
    int channels[3];
    for (int c = 0; c < 3; c++) {
        const float v = std::min(std::max(out.at<cv::Vec3f>(0, 0)[c], 0.0f), 1.0f);
        channels[c] = static_cast<int>(std::nearbyint(v * 255.0f));  // halves to even, as round()
    }
    std::snprintf(color, 7, "%02X%02X%02X", channels[0], channels[1], channels[2]);
    return true;
}

// x ** 2 of a numpy or Python scalar is pow(), which in halfway cases rounds differently from x * x. The exponent is
// volatile so the compiler keeps the call.
template <typename Float>
Float scalar_square(Float value) {
    volatile Float two = 2;
    return std::pow(value, static_cast<Float>(two));
}

// Runs one operation; no C++ exception leaves it.
template <typename Operation>
int guard(char **error, Operation operation) {
    try {
        return operation();
    } catch (const std::exception &e) {
        *error = strdup(e.what());
    } catch (...) {
        *error = strdup("unknown OpenCV error");
    }
    return VISION_FAILED;
}

}  // namespace

struct vision_photo {
    cv::Mat image;
    std::vector<vision_box> boxes;
};

extern "C" {

int vision_open(const char *path, vision_photo **photo, vision_found *found, char **error) {
    return guard(error, [&]() -> int {
        std::unique_ptr<vision_photo> p(new vision_photo);
        p->image = cv::imread(path, cv::IMREAD_COLOR);  // applies EXIF orientation
        // The background's plane needs three points
        if (p->image.total() < 3) return VISION_UNREADABLE;
        cv::Mat small;
        found->scale = shrink(p->image, small, kWorkSize, true);
        p->boxes = find_bricks(small);
        found->work_height = small.rows;
        found->work_area = small.rows * small.cols;
        found->count = static_cast<int>(p->boxes.size());
        found->boxes = p->boxes.data();
        *photo = p.release();
        return VISION_OK;
    });
}

int vision_write_crop(vision_photo *photo, vision_box box, const char *path, char **error) {
    return guard(error, [&]() -> int {
        const cv::Mat &image = photo->image;
        const int pad = std::max(static_cast<int>(kPadding * std::max(box.w, box.h)), 12);
        const int top = std::max(box.y - pad, 0), bottom = std::min(box.y + box.h + pad, image.rows);
        const int left = std::max(box.x - pad, 0), right = std::min(box.x + box.w + pad, image.cols);
        const cv::Mat crop = image(cv::Range(top, bottom), cv::Range(left, right));
        if (!cv::imwrite(path, crop, {cv::IMWRITE_JPEG_QUALITY, 92})) {
            *error = strdup("cannot write the crop");
            return VISION_FAILED;
        }
        return VISION_OK;
    });
}

void vision_close(vision_photo *photo) { delete photo; }

int vision_measure_color(const char *path, char color[7], char **error) {
    return guard(error, [&]() -> int {
        const cv::Mat image = cv::imread(path, cv::IMREAD_COLOR);
        if (image.empty()) return VISION_UNREADABLE;
        return measure(image, color) ? VISION_OK : VISION_NOTHING;
    });
}

int vision_ai_jpeg(const char *path, unsigned char **jpeg, size_t *size, char **error) {
    return guard(error, [&]() -> int {
        cv::Mat picture = cv::imread(path, cv::IMREAD_COLOR);
        if (picture.empty()) return VISION_UNREADABLE;
        cv::Mat shrunk;
        shrink(picture, shrunk, kMaxImageSide, false);
        picture.release();
        std::vector<unsigned char> encoded;
        if (!cv::imencode(".jpg", shrunk, encoded, {cv::IMWRITE_JPEG_QUALITY, 85})) {
            *error = strdup("cannot encode the photo");
            return VISION_FAILED;
        }
        *jpeg = static_cast<unsigned char *>(std::malloc(encoded.size()));
        if (*jpeg == nullptr) {
            *error = strdup("out of memory");
            return VISION_FAILED;
        }
        std::memcpy(*jpeg, encoded.data(), encoded.size());
        *size = encoded.size();
        return VISION_OK;
    });
}

// CIE94 color difference with the catalog color as reference, in the float32 and float64 steps numpy takes.
double vision_color_distance(const int measured[3], const int catalog[3]) {
    try {
        cv::Vec3f ref_rgb, sample_rgb;
        for (int c = 0; c < 3; c++) {
            ref_rgb[c] = static_cast<float>(catalog[c] / 255.0);
            sample_rgb[c] = static_cast<float>(measured[c] / 255.0);
        }
        const cv::Vec3f ref = to_lab(ref_rgb), sample = to_lab(sample_rgb);
        const double c_ref = chroma(ref), c_sample = chroma(sample);
        const float d_l = ref[0] - sample[0];
        const double d_c = c_ref - c_sample;
        const float d_a = ref[1] - sample[1], d_b = ref[2] - sample[2];
        const float chroma_change = static_cast<float>(scalar_square(d_c));
        const float d_h_sq = std::max(scalar_square(d_a) + scalar_square(d_b) - chroma_change, 0.0f);
        const float lightness = d_l / kColorLightness;
        const double chroma_term = scalar_square(d_c / (1 + 0.045 * c_ref));
        const float hue = static_cast<float>(scalar_square(1 + 0.015 * c_ref));
        const float sum = scalar_square(lightness) + static_cast<float>(chroma_term) + d_h_sq / hue;
        return std::sqrt(sum);
    } catch (...) {
        return std::numeric_limits<double>::quiet_NaN();
    }
}

void vision_set_threads(int threads) {
    try {
        cv::setNumThreads(threads);
    } catch (...) {
    }
}

int vision_threads(void) {
    try {
        return cv::getNumThreads();
    } catch (...) {
        return 0;
    }
}

const char *vision_version(void) { return CV_VERSION; }

const char *vision_build_information(void) {
    try {
        static const std::string information = cv::getBuildInformation();
        return information.c_str();
    } catch (...) {
        return "";
    }
}

}  // extern "C"

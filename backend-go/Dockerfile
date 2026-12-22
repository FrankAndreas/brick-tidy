# The Go backend's image. Built from the repository root (CI builds every image with context "."):
#   docker build -f backend-go/Dockerfile .                  the app
#   docker build -f backend-go/Dockerfile --target dev .     the toolchain, for scripts/go-dev.sh
#
# Stage "opencv": OpenCV built from source, static, with only what the picture code needs. Python's wheel is the same
# release with the same CPU baseline, dispatch, IPP and codec libraries, so both find the same bricks. It depends on
# nothing in this repository, so code changes never rebuild it.
FROM debian:trixie-slim AS opencv

# nasm: without it libjpeg-turbo is built without SIMD
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates cmake curl g++ make nasm pkg-config \
    && rm -rf /var/lib/apt/lists/*

ARG OPENCV_VERSION=5.1.0
ARG OPENCV_SHA256=638c1dae7e37e45afea21aa217dc667ad7cf57acc66cdf652c074f1e0e5ad6d2
# Compile jobs; empty: half of the CPU cores
ARG OPENCV_JOBS=
RUN curl -fsSL --retry 5 --retry-delay 30 -o /tmp/opencv.tar.gz \
        "https://github.com/opencv/opencv/archive/refs/tags/${OPENCV_VERSION}.tar.gz" \
    && echo "${OPENCV_SHA256}  /tmp/opencv.tar.gz" | sha256sum -c - \
    && mkdir /tmp/opencv && tar -xzf /tmp/opencv.tar.gz -C /tmp/opencv --strip-components=1 \
    && cmake -S /tmp/opencv -B /tmp/build \
        -DCMAKE_BUILD_TYPE=Release \
        -DCMAKE_INSTALL_PREFIX=/opt/opencv \
        -DCMAKE_INSTALL_LIBDIR=lib \
        -DBUILD_SHARED_LIBS=OFF \
        -DBUILD_LIST=core,imgproc,imgcodecs \
        -DCPU_BASELINE=SSE3 \
        -DWITH_IPP=ON \
        -DOPENCV_GENERATE_PKGCONFIG=ON \
        -DOPENCV_FORCE_3RDPARTY_BUILD=ON \
        -DBUILD_ZLIB=ON -DBUILD_JPEG=ON -DBUILD_PNG=ON -DBUILD_WEBP=ON \
        -DWITH_JPEG=ON -DWITH_PNG=ON -DWITH_WEBP=ON \
        -DWITH_TIFF=OFF -DWITH_OPENJPEG=OFF -DWITH_JASPER=OFF -DWITH_JPEGXL=OFF -DWITH_AVIF=OFF -DWITH_OPENEXR=OFF \
        -DWITH_IMGCODEC_GIF=OFF -DWITH_IMGCODEC_HDR=OFF -DWITH_IMGCODEC_SUNRASTER=OFF -DWITH_IMGCODEC_PXM=OFF \
        -DWITH_IMGCODEC_PFM=OFF \
        -DWITH_OPENCL=OFF -DWITH_LAPACK=OFF -DWITH_EIGEN=OFF -DWITH_PROTOBUF=OFF -DWITH_FLATBUFFERS=OFF \
        -DWITH_ITT=OFF -DWITH_VA=OFF \
        -DBUILD_TESTS=OFF -DBUILD_PERF_TESTS=OFF -DBUILD_EXAMPLES=OFF -DBUILD_DOCS=OFF -DBUILD_opencv_apps=OFF \
        -DBUILD_JAVA=OFF -DBUILD_opencv_python2=OFF -DBUILD_opencv_python3=OFF -DOPENCV_PYTHON_SKIP_DETECTION=ON \
    && cmake --build /tmp/build --parallel "${OPENCV_JOBS:-$((($(nproc) + 1) / 2))}" \
    && cmake --install /tmp/build \
    && rm -rf /tmp/build /tmp/opencv /tmp/opencv.tar.gz /opt/opencv/bin /opt/opencv/share

# Stage "dev": the Go toolchain on top of OpenCV, for scripts/go-dev.sh and CI.
FROM golang:1.27.5-trixie AS dev

COPY --from=opencv /opt/opencv /opt/opencv
ENV PKG_CONFIG_PATH=/opt/opencv/lib/pkgconfig

# Cache folder for the named volume scripts/go-dev.sh mounts; writable for whichever user the container runs as
# (a new volume takes over this folder's permissions)
RUN mkdir -m 1777 /go-cache

# Stage "build": the program, with OpenCV and SQLite linked in.
FROM dev AS build
WORKDIR /src
COPY backend-go/go.mod backend-go/go.sum ./
RUN go mod download
COPY backend-go/cmd cmd
COPY backend-go/internal internal
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /brick-tidy ./cmd/brick-tidy

# Stage "runtime" (the default): the program and the frontend.
FROM debian:trixie-slim AS runtime

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=build /brick-tidy /usr/local/bin/brick-tidy
COPY frontend /app/frontend

# Runs as an unprivileged user; compose files may choose another one (PUID/PGID)
# as long as it owns the data folder.
RUN groupadd -g 1000 app && useradd -u 1000 -g app -M -d /data app \
    && mkdir /data && chown app:app /data

# GOMEMLIMIT: the garbage collector keeps Go's share small. MALLOC_ARENA_MAX: glibc keeps freed memory of OpenCV in
# two arenas instead of eight per core.
ENV DATA_DIR=/data \
    FRONTEND_DIR=/app/frontend \
    GOMEMLIMIT=64MiB \
    MALLOC_ARENA_MAX=2
VOLUME /data
EXPOSE 8080
USER 1000:1000
WORKDIR /app
HEALTHCHECK --interval=30s --timeout=10s --start-period=15s --retries=3 \
    CMD ["brick-tidy", "healthcheck"]
ENTRYPOINT ["brick-tidy"]
CMD ["serve"]

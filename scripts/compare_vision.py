"""The Python side of scripts/compare-vision.sh; runs inside the Python image (cv2, numpy and the app package).

photos <dir>            make the invented photos of the spec's "Picture comparison"
dump <photos> <crops>   what Python finds: boxes, colors and file hashes, as JSON
pairs                   1000 random color pairs, as JSON
distances < pairs       Python's color_distance of each pair, as JSON
compare <python.json> <go.json> <python-distances.json> <go-distances.json>
measure-photo <file>    a 12 MP photo of 8 bricks
time <photo>            the picture work of 5 uploads of one photo, as Python does it
"""

import base64
import hashlib
import json
import struct
import sys
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import cv2
import numpy as np

BOX_TOLERANCE, COLOR_TOLERANCE, DISTANCE_TOLERANCE = 2, 3, 0.05

# blue, green, red
COLORS = [
    (9, 26, 201), (191, 85, 0), (21, 205, 242), (85, 89, 99), (65, 120, 35), (24, 138, 254),
    (242, 243, 242), (19, 5, 27), (164, 158, 160), (99, 52, 10), (157, 196, 228), (18, 42, 88),
    (75, 159, 74), (120, 49, 129), (200, 112, 228), (227, 190, 180),
]


def surface(rng, height, width, kind):
    image = np.empty((height, width, 3), np.float32)
    if kind == "wood":
        image[:] = (95, 140, 185)
        ys, xs = np.mgrid[0:height, 0:width].astype(np.float32)
        bend = 14 * np.sin(xs / width * 7 + rng.uniform(0, 6)) + 6 * np.sin(xs / width * 23)
        grain = np.sin((ys + bend) / (height / 90)) + 0.6 * np.sin((ys + 2 * bend) / (height / 320))
        image += (grain * 11)[..., None]
        fibres = rng.normal(0, 9, (height, width // 8 + 1)).astype(np.float32)
        image += cv2.resize(fibres, (width, height))[..., None]
    else:
        image[:] = {"plain": (225, 228, 230), "noisy": (200, 204, 208), "gray": (128, 130, 131),
                    "dark": (50, 48, 47), "green": (90, 140, 70), "white": (244, 244, 244)}[kind]
    sigma = {"noisy": 16, "wood": 4}.get(kind, 5)
    image += rng.normal(0, sigma, image.shape)
    return image


def light(rng, image, kind):
    height, width = image.shape[:2]
    ys, xs = np.mgrid[0:height, 0:width].astype(np.float32)
    if kind == "falloff":
        image *= (0.92 + 0.08 * xs / width)[..., None]
    elif kind == "uneven":
        image *= (0.6 + 0.3 * xs / width + 0.15 * ys / height)[..., None]
    elif kind == "lamp":
        cx, cy = rng.uniform(0.2, 0.8) * width, rng.uniform(0.2, 0.8) * height
        distance = np.hypot(xs - cx, ys - cy) / max(width, height)
        image *= (1.12 - 0.55 * distance)[..., None]
    elif kind == "warm":
        image *= np.array([0.78, 0.92, 1.05], np.float32)
    return image


def draw_bricks(rng, image, count, palette=COLORS, shadows=True):
    """Bricks in a jittered grid, turned, with studs, a darker side and a shadow."""
    if count == 0:
        return
    height, width = image.shape[:2]
    columns = int(np.ceil(np.sqrt(count * width / height)))
    rows = int(np.ceil(count / columns))
    cell_w, cell_h = width / columns, height / rows
    cells = rng.permutation(columns * rows)[:count]
    for cell in cells:
        cx = (cell % columns + 0.5 + rng.uniform(-0.12, 0.12)) * cell_w
        cy = (cell // columns + 0.5 + rng.uniform(-0.12, 0.12)) * cell_h
        unit = min(cell_w, cell_h) / 8
        studs_long, studs_short = int(rng.integers(1, 5)), int(rng.integers(1, 3))
        w, h = unit * max(studs_long, 1.3), unit * max(studs_short, 1.0)
        angle = float(rng.uniform(0, 180))
        color = np.array(palette[int(rng.integers(len(palette)))], np.float32)
        corners = cv2.boxPoints(((float(cx), float(cy)), (float(w), float(h)), angle)).astype(np.int32)
        if shadows:
            offset = np.array([unit * 0.18, unit * 0.22]).astype(np.int32)
            shade = np.zeros(image.shape[:2], np.uint8)
            cv2.fillPoly(shade, [corners + offset], 255)
            image[shade > 0] *= 0.72
        cv2.fillPoly(image, [corners], color.tolist(), cv2.LINE_AA)
        cv2.polylines(image, [corners], True, (color * 0.7).tolist(), max(int(unit / 14), 1), cv2.LINE_AA)
        turn = np.radians(angle)
        along, across = np.array([np.cos(turn), np.sin(turn)]), np.array([-np.sin(turn), np.cos(turn)])
        for i in range(studs_long):
            for j in range(studs_short):
                point = (np.array([cx, cy]) + along * ((i + 0.5) / studs_long - 0.5) * w
                         + across * ((j + 0.5) / studs_short - 0.5) * h)
                radius = int(unit * 0.3)
                centre = (int(point[0]), int(point[1]))
                cv2.circle(image, centre, radius, (color * 0.75).tolist(), -1, cv2.LINE_AA)
                cv2.circle(image, (centre[0] - radius // 5, centre[1] - radius // 5), int(radius * 0.8),
                           np.minimum(color * 1.12 + 6, 255).tolist(), -1, cv2.LINE_AA)


def make(seed, height, width, kind="plain", lighting="falloff", bricks=6, **options):
    rng = np.random.default_rng(seed)
    image = surface(rng, height, width, kind)
    draw_bricks(rng, image, bricks, **options)
    image = light(rng, image, lighting)
    return np.clip(image, 0, 255).astype(np.uint8)


def jpeg_bytes(image, quality=95):
    return cv2.imencode(".jpg", image, [cv2.IMWRITE_JPEG_QUALITY, quality])[1].tobytes()


def with_orientation(data, orientation):
    """Puts an EXIF block with this orientation behind the JPEG's start marker."""
    tiff = b"II*\0" + struct.pack("<IHHHIII", 8, 1, 0x0112, 3, 1, orientation, 0)
    body = b"Exif\0\0" + tiff
    return data[:2] + b"\xff\xe1" + struct.pack(">H", len(body) + 2) + body + data[2:]


def turned(image, orientation):
    """The stored pixels of a picture that shows as `image` with this EXIF orientation."""
    if orientation == 3:
        return cv2.rotate(image, cv2.ROTATE_180)
    if orientation == 6:
        return cv2.rotate(image, cv2.ROTATE_90_COUNTERCLOCKWISE)
    if orientation == 8:
        return cv2.rotate(image, cv2.ROTATE_90_CLOCKWISE)
    return cv2.flip(image, 1)


def make_photos(out: Path):
    out.mkdir(parents=True, exist_ok=True)
    jobs = []

    def add(name, *args, encode=None, **kwargs):
        jobs.append((name, args, kwargs, encode))

    sizes = [(1200, 1600), (1600, 1200), (3000, 4000), (2268, 4032)]
    kinds = ["plain", "noisy", "wood", "gray", "dark", "green", "white"]
    seed = 100
    for i, kind in enumerate(kinds):
        for j, bricks in enumerate([4, 9]):
            add(f"{kind}-{bricks}.jpg", seed, *sizes[(i + 2 * j) % 4], kind=kind, bricks=bricks)
            seed += 1
    for i, lighting in enumerate(["uneven", "lamp", "warm"]):
        for j, kind in enumerate(["plain", "wood", "gray"]):
            add(f"{lighting}-{kind}.jpg", seed, *sizes[(i + j) % 4], kind=kind, lighting=lighting, bricks=5 + i + j)
            seed += 1
    add("pile.jpg", seed, 3000, 4000, bricks=30)
    add("same-as-surface.jpg", seed + 1, 1200, 1600, bricks=6, palette=[(225, 228, 230), (164, 158, 160)])
    add("no-shadows.jpg", seed + 2, 3000, 4000, bricks=8, shadows=False)
    add("small-12mp.jpg", seed + 3, 3000, 4000, bricks=60)
    for orientation in (2, 3, 6, 8):
        add(f"exif-{orientation}.jpg", 200 + orientation, 1500, 2000, bricks=5,
            encode=lambda image, o=orientation: with_orientation(jpeg_bytes(turned(image, o)), o))
    png = lambda image: cv2.imencode(".png", image)[1].tobytes()
    webp = lambda quality: lambda image: cv2.imencode(".webp", image, [cv2.IMWRITE_WEBP_QUALITY, quality])[1].tobytes()
    add("png-plain.png", 210, 1200, 1600, bricks=5, encode=png)
    add("png-wood.png", 211, 3000, 4000, kind="wood", bricks=7, encode=png)
    add("webp-plain.webp", 212, 1200, 1600, bricks=5, encode=webp(85))
    add("webp-noisy.webp", 213, 3000, 4000, kind="noisy", bricks=7, encode=webp(80))
    add("webp-lossless.webp", 214, 900, 1200, bricks=4, encode=webp(101))
    add("low-quality.jpg", 215, 1500, 2000, bricks=6, encode=lambda image: jpeg_bytes(image, 40))
    add("tiny.jpg", 216, 120, 160, bricks=2)
    add("narrow.jpg", 217, 40, 2400, bricks=3)

    def write(job):
        name, args, kwargs, encode = job
        (out / name).write_bytes((encode or jpeg_bytes)(make(*args, **kwargs)))

    with ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(write, jobs))

    # one brick filling the frame, and an empty surface
    for name, size, color in [("close-up.jpg", (1200, 1600), COLORS[0]), ("close-up-12mp.jpg", (3000, 4000), COLORS[2])]:
        image = surface(np.random.default_rng(220), *size, "plain")
        cv2.rectangle(image, (size[1] // 12, size[0] // 12), (size[1] * 11 // 12, size[0] * 11 // 12), color, -1)
        (out / name).write_bytes(jpeg_bytes(np.clip(image, 0, 255).astype(np.uint8)))
    for name, kind, size in [("empty.jpg", "plain", (1200, 1600)), ("empty-wood.jpg", "wood", (3000, 4000)),
                             ("empty-noisy.jpg", "noisy", (1500, 2000))]:
        (out / name).write_bytes(jpeg_bytes(make(221, *size, kind=kind, bricks=0)))

    # cut off, as an upload over bad Wi-Fi
    whole = jpeg_bytes(make(230, 1500, 2000, bricks=6))
    for percent in (30, 50, 85, 99):
        (out / f"cut-{percent}.jpg").write_bytes(whole[: len(whole) * percent // 100])
    (out / "cut-header.jpg").write_bytes(whole[:100])
    for name, ending in [("cut-png.png", ".png"), ("cut-webp.webp", ".webp")]:
        data = cv2.imencode(ending, make(231, 900, 1200, bricks=4))[1].tobytes()
        (out / name).write_bytes(data[: len(data) // 2])
    (out / "not-an-image.jpg").write_bytes(b"not an image")


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def dump(photos: Path, crops: Path):
    from app.services import ai, colors, detector

    results = {}
    for path in sorted(photos.iterdir()):
        result = {"boxes": [], "colors": [], "crops": [], "ai": ""}
        try:
            found = detector.detect(path, crops / path.name)
        except ValueError as exc:
            results[path.name] = result | {"error": str(exc)}
            continue
        for crop in found:
            result["boxes"].append(list(crop.bbox) if crop.bbox else None)
            result["colors"].append(colors.measure_color(crop.path) or "")
            result["crops"].append(sha256(Path(crop.path).read_bytes()))
        result["ai"] = sha256(base64.b64decode(ai.image(path)["data"]))
        results[path.name] = result
    json.dump(results, sys.stdout)


def pairs():
    rng = np.random.default_rng(300)
    values = rng.integers(0, 256, (1000, 6))
    json.dump([["%02X%02X%02X" % tuple(v[:3]), "%02X%02X%02X" % tuple(v[3:])] for v in values], sys.stdout)


def distances():
    from app.services.colors import color_distance

    json.dump([color_distance(measured, catalog) for measured, catalog in json.load(sys.stdin)], sys.stdout)


def channels(color):
    return [int(color[i : i + 2], 16) for i in (0, 2, 4)]


def compare(python_file, go_file, python_distances, go_distances):
    python, go = json.loads(Path(python_file).read_text()), json.loads(Path(go_file).read_text())
    failures = []
    largest_box = largest_color = bricks = same_crops = crops = same_ai = readable = 0
    for name in sorted(python.keys() | go.keys()):
        p, g = python.get(name), go.get(name)
        if p is None or g is None:
            failures.append(f"{name}: missing on one side")
            continue
        if p.get("error") != g.get("error"):
            failures.append(f"{name}: error {p.get('error')!r} in Python, {g.get('error')!r} in Go")
            continue
        if len(p["boxes"]) != len(g["boxes"]):
            failures.append(f"{name}: {len(p['boxes'])} bricks in Python, {len(g['boxes'])} in Go")
            continue
        if "error" not in p:
            readable += 1
            same_ai += p["ai"] == g["ai"]
            if p["ai"] != g["ai"]:
                failures.append(f"{name}: the AI photo has other bytes")
        for i, (a, b) in enumerate(zip(p["boxes"], g["boxes"])):
            bricks += 1
            crops += 1
            same_crops += p["crops"][i] == g["crops"][i]
            if p["crops"][i] != g["crops"][i]:
                failures.append(f"{name} brick {i}: the crop has other bytes")
            if (a is None) != (b is None):
                failures.append(f"{name} brick {i}: box {a} in Python, {b} in Go")
            elif a is not None:
                off = max(abs(x - y) for x, y in zip(a, b))
                largest_box = max(largest_box, off)
                if off > BOX_TOLERANCE:
                    failures.append(f"{name} brick {i}: box {a} in Python, {b} in Go")
            ca, cb = p["colors"][i], g["colors"][i]
            if bool(ca) != bool(cb):
                failures.append(f"{name} brick {i}: color {ca!r} in Python, {cb!r} in Go")
            elif ca:
                off = max(abs(x - y) for x, y in zip(channels(ca), channels(cb)))
                largest_color = max(largest_color, off)
                if off > COLOR_TOLERANCE:
                    failures.append(f"{name} brick {i}: color {ca} in Python, {cb} in Go")

    a, b = json.loads(Path(python_distances).read_text()), json.loads(Path(go_distances).read_text())
    largest_distance = max(abs(x - y) for x, y in zip(a, b))
    if len(a) != 1000 or len(b) != 1000 or not largest_distance <= DISTANCE_TOLERANCE:
        failures.append(f"color distances: {len(a)}/{len(b)} values, largest difference {largest_distance}")

    for name in sorted(python):
        if name.startswith("cut-"):
            r = python[name]
            print(f"{name}: {r.get('error') or r['boxes']}")
    errors = sum("error" in r for r in python.values())
    colored = sum(bool(c) for r in python.values() for c in r["colors"])
    print(f"photos: {len(python)} ({errors} unreadable in both), bricks: {bricks} ({colored} with a color)")
    print(f"largest box difference: {largest_box} px, largest color channel difference: {largest_color}")
    print(f"byte-identical crops: {same_crops}/{crops}, byte-identical AI photos: {same_ai}/{readable}")
    print(f"color distance: {len(a)} pairs, largest difference {largest_distance:.2g}")
    print(f"mismatches: {len(failures)}")
    for failure in failures:
        print("  " + failure)
    sys.exit(bool(failures))


def measure_photo(out: Path):
    out.write_bytes(jpeg_bytes(make(400, 3000, 4000, bricks=8)))


def timing(photo: Path):
    from app.services import colors, detector

    seconds = []
    with tempfile.TemporaryDirectory() as tmp:
        for _ in range(5):
            start = time.perf_counter()
            found = detector.detect(photo, Path(tmp))
            with ThreadPoolExecutor(max_workers=4) as pool:
                list(pool.map(lambda crop: colors.measure_color(crop.path), found))
            seconds.append(time.perf_counter() - start)
    json.dump({"bricks": len(found), "threads": cv2.getNumThreads(), "seconds": seconds}, sys.stdout)


if __name__ == "__main__":
    command, *args = sys.argv[1:]
    {
        "photos": lambda: make_photos(Path(args[0])),
        "dump": lambda: dump(Path(args[0]), Path(args[1])),
        "pairs": pairs,
        "distances": distances,
        "compare": lambda: compare(*args),
        "measure-photo": lambda: measure_photo(Path(args[0])),
        "time": lambda: timing(Path(args[0])),
    }[command]()

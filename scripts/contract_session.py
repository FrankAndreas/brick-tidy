"""The contract check's API session (scripts/contract-check.sh starts it, a mode at a time):

  photos <dir>   inside the Python image: the invented photos, drawn with scripts/compare_vision.py
  fakes <work>   inside the Python image: stands in for Brickognize, Rebrickable, Infomaniak and Claude, and writes
                 down every request
  session ...    on the host (standard library only): starts both backends, sends each the same requests and compares

Compared are the status, all headers but IGNORED_HEADERS, and the body (JSON by its values, so "0" is not 0 and false
not 0; anything else by its bytes); what the stand-ins were asked (headers that matter, multipart fields and file
hashes, JSON bodies; boundaries and random file names aside); the commands' exit status and output; all rows of all
tables, the schema and the files on disk. An answer may differ only where ALLOWED says so: at that one step, by the
spec's numbered "Deliberate differences", with exactly these two answers, and it must then differ.

Not compared, or not exactly: a 422 only by its status and that both have a detail (2); the technical part after
"Brickognize request failed: " (3); random file names, by the order they appear; times, by lying within the check; the
spaces of JSON; 1 and 1.0 (counted and reported); the order of requests made at once.
"""

import base64
import hashlib
import json
import os
import re
import socket
import sqlite3
import struct
import sys
import threading
import time
import urllib.parse
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path

TOKEN, PRODUCT, ANTHROPIC, REBRICKABLE = (
    "invented-infomaniak-token", "424242", "sk-ant-invented-for-the-contract-check", "invented-rebrickable-key")
SECRETS = (TOKEN, PRODUCT, ANTHROPIC, REBRICKABLE)


# --- photos (inside the Python image) ----------------------------------------------------------------------------

def make_photos(out: Path):
    import cv2
    import numpy as np

    sys.path.insert(0, str(Path(__file__).parent))
    from compare_vision import jpeg_bytes, make, turned, with_orientation

    def put(name, data):
        (out / name).write_bytes(data)

    put("four.jpg", jpeg_bytes(make(11, 1200, 1600, bricks=4)))
    put("one.jpg", jpeg_bytes(make(12, 900, 1200, bricks=1)))
    put("eight.jpg", jpeg_bytes(make(13, 1500, 2000, kind="wood", bricks=8)))
    put("five.png", cv2.imencode(".png", make(14, 900, 1200, bricks=5))[1].tobytes())
    put("three.webp", cv2.imencode(".webp", make(15, 900, 1200, bricks=3), [cv2.IMWRITE_WEBP_QUALITY, 80])[1].tobytes())
    put("exif.jpg", with_orientation(jpeg_bytes(turned(make(16, 900, 1200, bricks=3), 6)), 6))
    put("empty.jpg", jpeg_bytes(make(17, 900, 1200, bricks=0)))
    whole = jpeg_bytes(make(18, 900, 1200, bricks=4))
    put("cut.jpg", whole[: len(whole) // 2])
    put("cut-header.jpg", whole[:100])
    put("not-an-image.jpg", b"not an image")
    put("zero.jpg", b"")
    small = make(19, 900, 1200, bricks=2)
    put("gif.jpg", cv2.imencode(".gif", small)[1].tobytes())
    put("two-pixels.png", cv2.imencode(".png", np.full((1, 2, 3), 200, np.uint8))[1].tobytes())


# --- the stand-ins (inside the Python image) ---------------------------------------------------------------------

UUID = re.compile(r"[0-9a-f]{32}")


def brickognize_items(data):
    """Chosen by the file's content, so both backends get the same whatever order they ask in."""
    def item(id_, score, name="Part", type_="part", **more):
        return {"id": id_, "name": name, "score": score, "type": type_, **more}

    variants = [
        [item("3002", 0.4, "Brick 2 x 3"), item("3001", 0.9, "Brick 2 x 4", img_url="https://img.example/3001.png"),
         item("fig-1", 0.95, "A figure", "fig")],
        [item("3001pb007", 0.8, "Printed"), item(3003, 0.8, "A numeric id"), item("", 0.99)],
        [item("4032", 0.7, "Plate round <&>")],
        [item("bl999", 0.95, "Only BrickLink knows it"), item("boom", 0.2)],
        [],
        [item("zz1", 0.3, "Unsure")],
        [item(f"300{i}", 0.1 * i, f"Candidate {i}") for i in (1, 2, 3, 5, 6, 7, 8)] + [{"id": "98138", "name": "No score"}],
    ]
    return variants[hashlib.sha256(data).digest()[0] % len(variants)]


def fakes(work: Path):
    import email.policy
    import http.server
    import ssl
    from email.parser import BytesParser

    scenario = {"bk": "normal", "sets": "confident", "ai": "ok"}
    lock = threading.Lock()

    def parts_of(content_type, body):
        message = BytesParser(policy=email.policy.HTTP).parsebytes(
            b"Content-Type: " + content_type.encode() + b"\r\n\r\n" + body)
        out = []
        for part in message.iter_parts():
            data = part.get_payload(decode=True)
            out.append({"name": part.get_param("name", header="content-disposition"),
                        "filename": part.get_filename(), "type": part["Content-Type"],
                        "sha256": hashlib.sha256(data).hexdigest(), "size": len(data)})
        return out, message

    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *args):
            pass

        def send(self, status, data, content_type="application/json", headers=()):
            data = data if isinstance(data, bytes) else json.dumps(data).encode()
            self.send_response(status)
            for key, value in (("Content-Type", content_type), ("Content-Length", str(len(data))),
                               ("Connection", "close"), *headers):
                self.send_header(key, value)
            self.end_headers()
            self.wfile.write(data)
            self.close_connection = True

        def reset(self):
            self.connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
            self.close_connection = True
            self.connection.close()

        def do_GET(self):
            self.handle_one()

        def do_POST(self):
            self.handle_one()

        def handle_one(self):
            body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
            if self.path == "/_control":
                scenario.clear()
                scenario.update(json.loads(body))
                return self.send(200, {})
            headers = {k.lower(): v for k, v in self.headers.items()}
            record = {"from": self.client_address[0], "method": self.command, "path": self.path,
                      "host": headers.get("host"), "chunked": "transfer-encoding" in headers,
                      "headers": {k: headers[k] for k in (
                          "authorization", "x-api-key", "anthropic-version", "anthropic-beta", "content-type",
                          "content-encoding", "idempotency-key", "cookie") if k in headers}}
            content_type = headers.get("content-type", "")
            files = []
            if content_type.startswith("multipart/"):
                files, message = parts_of(content_type, body)
                record["headers"]["content-type"] = "multipart/form-data"
                record["parts"] = [{**f, "filename": f["filename"] and UUID.sub("U", f["filename"])} for f in files]
                files = [part.get_payload(decode=True) for part in message.iter_parts()]
            elif body:
                record["json"] = shortened(json.loads(body))
                if isinstance(record["json"], dict):
                    record["response_format"] = "response_format" in record["json"]
            with lock, (work / "state" / "asked.jsonl").open("a") as log:
                log.write(json.dumps(record, sort_keys=True) + "\n")
            try:
                self.answer(body, files)
            except (BrokenPipeError, ConnectionResetError):
                pass

        def answer(self, body, files):
            path = urllib.parse.urlsplit(self.path)
            if path.path.startswith(("/media/downloads/", "/moved/")):
                file = work / "state" / "cdn" / path.path.rsplit("/", 1)[-1]
                if not file.exists():
                    return self.send(404, b"gone", "text/plain")
                if path.path.startswith("/media/downloads/colors."):
                    return self.send(302, {}, headers=[("Location", "/moved/" + file.name)])
                return self.send(200, file.read_bytes(), "application/gzip")
            if path.path in ("/predict/", "/predict/sets/"):
                sets = path.path == "/predict/sets/"
                mode = scenario["sets" if sets else "bk"]
                if mode == "500":
                    return self.send(500, b"oops", "text/plain")
                if mode == "reset":
                    return self.reset()
                if mode == "html":
                    return self.send(200, b"<html>maintenance</html>", "text/html")
                if mode == "redirect":
                    return self.send(302, {}, headers=[("Location", "/elsewhere")])
                if mode == "list":
                    return self.send(200, [])
                if mode == "null-score":
                    return self.send(200, {"items": [{"id": "1000-1" if sets else "3001", "name": "x", "score": None}]})
                if mode == "no-items":
                    return self.send(200, {"listing_id": "x"})
                if sets:
                    items = {
                        "confident": [{"id": "1000", "type": "set", "score": 0.8}, {"id": "1000-1", "type": "set", "score": 0.3},
                                      {"id": "77777-1", "type": "set", "score": 0.9}, {"id": "3001", "type": "part", "score": 1}],
                        "unsure": [{"id": "3000-1", "type": "set", "score": 0.2}],
                        "unknown": [{"id": "77777-1", "type": "set", "score": 0.9}],
                        "six": [{"id": f"40{i}-1", "score": i / 10} for i in range(1, 8)],
                    }[mode]
                    return self.send(200, {"listing_id": "x", "items": items})
                return self.send(200, {"listing_id": "x", "items": brickognize_items(files[0])})
            if path.path == "/api/v3/lego/parts/":
                asked = urllib.parse.parse_qs(path.query).get("bricklink_id", [""])[0]
                if asked == "boom" or scenario.get("rebrickable") == "500":
                    return self.send(500, {"detail": "boom"})
                known = {"bl999": ["3005", "3626"], "zz1": []}
                return self.send(200, {"results": [{"part_num": p} for p in known.get(asked, [])]})
            if path.path == f"/2/ai/{PRODUCT}/openai/v1/chat/completions":
                return self.infomaniak(json.loads(body))
            if path.path in ("/v1/messages", "/elsewhere"):
                if path.path == "/elsewhere" and scenario["ai"] != "redirect":
                    return self.send(404, {})
                return self.claude(json.loads(body))
            self.send(404, {"detail": "no such stand-in"})

        def good_answer(self, system, content):
            if "single LEGO part" in system:
                listing = next(c["text"] for c in content if c["type"] == "text")
                numbers = [line.split("\t")[0] for line in listing.splitlines()[1:]]
                return {"candidates": [
                    {"part_num": numbers[0], "confidence": 0.8, "reason": "two studs <&> é"},
                    {"part_num": "not-in-list", "confidence": 1, "reason": "x"},
                    {"part_num": numbers[-1], "confidence": 1.7, "reason": ""}]}
            return {"candidates": [
                {"set_num": "2000", "name": "Empty", "confidence": 0.9, "evidence": "box says 2000"},
                {"set_num": "3000-1", "name": "Odd", "confidence": -1, "evidence": ""},
                {"set_num": "88888-1", "name": "Unknown", "confidence": 0.99, "evidence": "x"},
                {"set_num": "1000-1", "name": "Main", "confidence": 0.6, "evidence": "the roof"}]}

        def infomaniak(self, request):
            mode = scenario["ai"]
            statuses = {"401": 401, "403": 403, "404": 404, "429": 429, "500": 500}
            if mode in statuses:
                return self.send(statuses[mode], {"error": {"message": "invented failure"}})
            if mode == "reset":
                return self.reset()
            if mode == "redirect":
                return self.send(302, {}, headers=[("Location", "/elsewhere")])
            if mode == "refuse-format" and "response_format" in request:
                return self.send(400, {"error": {"message": "response_format not supported"}})
            if mode == "unexpected":
                return self.send(200, {"choices": []})
            system = request["messages"][0]["content"]
            text = json.dumps(self.good_answer(system, request["messages"][1]["content"]))
            first = len(request["messages"]) == 2
            if mode == "bad" or mode == "bad-then-ok" and first:
                text = "I think it is a brick"
            elif mode == "schema-bad" and first:
                text = json.dumps({"candidates": [{"part_num": 1, "extra": True}], "more": []})
            elif mode == "fenced":
                text = f"Sure:\n```json\n{text}\n```\nDone."
            elif mode == "nan":
                text = '{"candidates": [{"set_num": "1000-1", "name": "n", "confidence": NaN, "evidence": "e"}]}'
            finish = "length" if mode == "length" else "stop"
            self.send(200, {"choices": [{"finish_reason": finish, "message": {"role": "assistant", "content": text}}]})

        def claude(self, request):
            mode = scenario["ai"]
            fast = [("retry-after-ms", "5"), ("request-id", "req_invented")]
            errors = {"401": (401, "authentication_error"), "429": (429, "rate_limit_error"),
                      "500": (500, "api_error"), "400": (400, "invalid_request_error"), "529": (529, "overloaded_error")}
            if mode in errors:
                status, kind = errors[mode]
                return self.send(status, {"type": "error", "error": {"type": kind, "message": "invented failure"}},
                                 headers=fast)
            if mode == "plain-500":
                return self.send(500, b"gateway trouble", "text/plain", headers=fast[:1])
            if mode == "reset":
                return self.reset()
            if mode == "redirect":
                if self.path.startswith("/elsewhere"):
                    mode = "ok"
                else:
                    return self.send(307, {}, headers=[("Location", "/elsewhere")])
            stop = {"refusal": "refusal", "length": "max_tokens"}.get(mode, "end_turn")
            text = json.dumps(self.good_answer(request["system"], request["messages"][0]["content"]))
            self.send(200, {"id": "msg_invented", "type": "message", "role": "assistant", "model": request["model"],
                            "content": [{"type": "text", "text": text}], "stop_reason": stop, "stop_sequence": None,
                            "usage": {"input_tokens": 1, "output_tokens": 1}})

    plain = http.server.ThreadingHTTPServer(("0.0.0.0", 80), Handler)
    tls = http.server.ThreadingHTTPServer(("0.0.0.0", 443), Handler)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(work / "certs" / "server.pem", work / "certs" / "key.pem")
    tls.socket = context.wrap_socket(tls.socket, server_side=True)
    threading.Thread(target=tls.serve_forever).start()
    plain.serve_forever()


def shortened(value):
    """A request's JSON with each photo replaced by its hash."""
    if isinstance(value, dict):
        return {k: shortened(v) for k, v in value.items()}
    if isinstance(value, list):
        return [shortened(v) for v in value]
    if isinstance(value, str) and len(value) > 3000 and re.fullmatch(r"(data:image/jpeg;base64,)?[A-Za-z0-9+/=]+", value):
        prefix, _, data = value.rpartition(",")
        return f"{prefix}<{hashlib.sha256(base64.b64decode(data)).hexdigest()[:20]}>"
    return value


# --- the catalog ---------------------------------------------------------------------------------------------------

COLOR_ROWS = [
    (-1, "[Unknown]", "0033B2", "f"), (0, "Black", "05131D", "f"), (1, "Blue", "0055BF", "f"), (2, "Green", "237841", "f"),
    (4, "Red", "C91A09", "f"), (14, "Yellow", "F2CD15", "f"), (15, "White", "F4F3F2", "f"), (25, "Orange", "FE8A18", "f"),
    (27, "Lime", "BBE90B", "f"), (28, "Dark Tan", "958A73", "f"), (71, "Light Bluish Gray", "A0A5A9", "f"),
    (72, "Dark Bluish Gray", "63595 5".replace(" ", ""), "f"), (19, "Tan", "E4CD9E", "f"), (70, "Reddish Brown", "582A12", "f"),
    (43, "Trans-Light Blue", "AEEFEC", "t"), (200, "No rgb", "", "f"), (201, "Odd <color> & é", "zzzzzz", "True"),
]
COLOR_IDS = [0, 1, 2, 4, 14, 15, 25, 71, 72, 19, 70]


def catalog_files():
    """The invented catalog as CSV texts."""
    parts = [("3001", "Brick 2 x 4"), ("3002", "Brick 2 x 3"), ("3003", "Brick 2 x 2"), ("3005", "Brick 1 x 1"),
             ("3626", "Minifig Head"), ("4032a", "Plate Round 2 x 2 A"), ("4032b", "Plate Round 2 x 2 B"),
             ("98138", 'Tile Round 1 x 1, "quoted"'), ("11153", "Slope Curved <2 x 4> & é"), ("3001pr0001", "Brick 2 x 4 printed"),
             ("3006", "Brick 2 x 10"), ("3007", "Brick 2 x 8"), ("3008", "Brick 1 x 8")]
    inventory_parts = [(1, "3001", 4, 9, "f", "")]  # an old version, which must not count
    for n, color in enumerate(COLOR_IDS):
        inventory_parts.append((2, "3001", color, 1 + n % 3, "f", f"https://img.example/3001-{color}.jpg" if n % 2 else ""))
    inventory_parts += [
        (2, "3001", 4, 2, "f", ""), (2, "3001", 4, 5, "t", ""), (2, "3002", 1, 2, "False", ""), (2, "3003", 4, 1, "f", ""),
        (2, "3003", 200, 3, "f", ""), (2, "3003", 9999, 2, "f", ""), (2, "4032a", 72, 4, "f", ""), (2, "4032b", 0, 1, "f", ""),
        (2, "98138", 15, 6, "f", ""), (2, "11153", 4, 2, "f", ""), (2, "3001pr0001", 14, 1, "f", ""), (2, "999", 4, 1, "f", ""),
        (3, "3626", 14, 1, "f", "https://img.example/head.jpg"), (3, "3005", 4, 2, "f", ""), (3, "3005", 1, 1, "t", ""),
        (4, "3005", 4, 2, "f", ""), (5, "3001", 201, 1, "f", ""), (6, "3001", 4, 1, "f", "")]
    sets = [("1000-1", "Main house", 2020, 1, 42, "https://img.example/1000.jpg"), ("2000-1", "No inventory", 2019, 1, 0, ""),
            ("3000-1", "Odd colour 100%_sure", 2018, "", "", ""), ("4000-1", "Zürich Tram", 2021, 2, 2, ""),
            ("1000-2", "Main house, second variant", 2022, 1, 1, "")]
    sets += [(f"40{i}-1", f"Small set {i}", 2000 + i % 4, 3, i, "") for i in range(1, 30)]
    tables = {
        "colors": ["id,name,rgb,is_trans"] + [_csv(r) for r in COLOR_ROWS],
        "parts": ["part_num,name,part_cat_id,part_material"] + [_csv((*p, 11, "Plastic")) for p in parts],
        "sets": ["set_num,name,year,theme_id,num_parts,img_url"] + [_csv(r) for r in sets],
        "inventories": ["id,version,set_num", "1,1,1000-1", "2,2,1000-1", "3,1,fig-000001", "4,1,4000-1", "5,1,3000-1",
                        "6,1,1000-2"] + [f"{100 + i},1,40{i}-1" for i in range(1, 30)],
        "inventory_parts": ["inventory_id,part_num,color_id,quantity,is_spare,img_url"] + [_csv(r) for r in inventory_parts]
                           + [f"{100 + i},3001,4,{i},f," for i in range(1, 30)],
        "inventory_minifigs": ["inventory_id,fig_num,quantity", "2,fig-000001,2", "2,fig-missing,1"],
        "part_relationships": ["rel_type,child_part_num,parent_part_num", "M,11153,61678", "A,3626,3626c",
                               "P,3001pr0001,3001", "M,4032a,4032", "A,4032b,4032a", "B,3005,3001", "M,3005,bl999"],
    }
    return {name: "\n".join(lines) + "\n" for name, lines in tables.items()}


def _csv(row):
    return ",".join('"' + str(v).replace('"', '""') + '"' for v in row)


def write_catalog(folder: Path, files, gzipped=("inventory_parts", "sets")):
    import gzip

    folder.mkdir(parents=True, exist_ok=True)
    for old in folder.iterdir():
        old.unlink()
    for name, text in files.items():
        if name in gzipped:
            (folder / f"{name}.csv.gz").write_bytes(gzip.compress(text.encode(), mtime=0))
        else:
            (folder / f"{name}.csv").write_text(text)


# --- the session (on the host) -------------------------------------------------------------------------------------

IGNORED_HEADERS = {"date", "server", "connection", "transfer-encoding"}
TIME = re.compile(r"\b\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\b")
BRICKOGNIZE_FAILED = re.compile(r"(Brickognize request failed: ).*?(?=$|; (?:Claude|Infomaniak|Cannot))", re.S)

# step -> (number in the spec's "Deliberate differences", Python's status, Go's status, text in Python's, text in Go's).
# The texts are looked for in the body as written out; None: not looked at.
ALLOWED = {
    "number as string": (1, 404, 422, "Detection not found", "valid integer"),
    "JSON body over 1 MiB": (14, 404, 413, "Detection not found", "Request body too large"),
    "NaN in a body": (15, 500, 422, "Internal Server Error", "detail"),
    "half a surrogate pair": (15, 500, 201, "Internal Server Error", "\ufffd"),
    "identify: a GIF named .jpg": (6, 200, 415, "candidates", "Cannot read image"),
    "upload: two pixels": (10, 201, 415, "detections", "Cannot read image"),
    "identify: a null score": (7, 500, 200, "Internal Server Error", "candidates"),
    "identify: Brickognize answers a list": (17, 500, 200, "Internal Server Error", "Brickognize request failed"),
    "claude: redirected": (17, 200, 200, '"claude"', "Claude request failed"),
    "a word where a number belongs": (12, 200, 500, "word", "Internal Server Error"),
    "upload: a colour that is no colour": (9, 500, 201, "Internal Server Error", "detections"),
    "detections: a colour that is no colour": (9, 500, 200, "Internal Server Error", "crop_url"),
    "malformed Range": (13, 400, 416, "ange", "invalid range"),
    "range of another unit": (13, 400, 416, "Only support bytes range", "invalid range"),
    "two ranges": (13, 206, 206, "multipart/byteranges", "multipart/byteranges"),
    "range past the end": (13, 416, 416, None, "failed to overlap"),
    "file: too many files": (20, 400, 400, "Too many files", "Too many fields"),
    "files: too many files": (20, 400, 400, "Too many files", "Too many fields"),
    "create refused 14": (15, 422, 400, "JSON decode error", "There was an error parsing the body"),
    "identify: AI answers NaN": (20, 500, 200, "Internal Server Error", "not valid JSON"),
    # not in the numbered list, but in the spec's "Stack": "FastAPI's /docs and /openapi.json go"
    "path /docs": ("Stack", 200, 404, None, "Not Found"),
    "path /openapi.json": ("Stack", 200, 404, None, "Not Found"),
    "path /redoc": ("Stack", 200, 404, None, "Not Found"),
    "out of the folder and back": (13, 200, 404, None, "Not Found"),
}


class Backend:
    def __init__(self, label, image, name, work: Path, root: Path):
        self.label, self.image, self.name, self.work, self.root = label, image, f"{name}-{label}", work, root
        self.network, self.ip, self.data = name, None, None

    def start(self, data: "Folder", env):
        self.data = data
        options = []
        for key, value in env.items():
            options += ["-e", f"{key}={value}"]
        run("docker", "run", "-d", "--name", self.name, "--network", self.network, "--user", f"{os.getuid()}:{os.getgid()}",
            "-v", f"{data.path}:/data", "-v", f"{self.root}/frontend:/app/frontend:ro", "-v", f"{self.work}/certs/ca.pem:/ca.pem:ro",
            "--add-host", f"api.infomaniak.com:{env['FAKE_IP']}", "--add-host", f"rebrickable.com:{env['FAKE_IP']}",
            "--add-host", "api.anthropic.com:127.0.0.1", "--add-host", "api.brickognize.com:127.0.0.1",
            "--add-host", f"cdn.rebrickable.com:{env['FAKE_IP']}", *options, self.image)
        self.ip = run("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", self.name).strip()
        for _ in range(200):
            try:
                if raw(self.ip, "GET", "/api/status")[0] == 200:
                    return
            except OSError:
                time.sleep(0.1)
        raise RuntimeError(f"{self.label} did not start:\n{self.logs()}")

    def logs(self):
        done = subprocess.run(["docker", "logs", self.name], capture_output=True, text=True, errors="replace")
        return done.stdout + done.stderr

    def stop(self):
        with (self.work / f"{self.label}.log").open("a") as log:
            log.write(self.logs())
        run("docker", "rm", "-f", self.name)

    def command(self, *args):
        done = subprocess.run(["docker", "exec", self.name, *args], capture_output=True, text=True, errors="replace")
        return done.returncode, done.stdout, done.stderr


class Folder:
    """One data folder, and the numbers its random file names got."""

    def __init__(self, path: Path):
        path.mkdir()
        self.path, self.names = path, {}

    def normalize(self, text):
        return UUID.sub(lambda m: self.names.setdefault(m.group(0), f"U{len(self.names) + 1}"), text)

    def real(self, text):
        for name, number in sorted(self.names.items(), key=lambda kv: -len(kv[1])):
            text = re.sub(rf"\b{number}(?![0-9])", name, text)
        return text


def run(*args):
    return subprocess.run(args, check=True, capture_output=True, text=True).stdout


def raw(ip, method, path, body=None, headers=(), port=8080):
    """(status, headers as pairs, body), the request written as it is."""
    with socket.create_connection((ip, port), timeout=60) as sock:
        lines = [f"{method} {path} HTTP/1.1"]
        names = {k.lower() for k, _ in headers}
        if "host" not in names:
            lines.append("Host: brick.test")
        lines.append("Connection: close")
        lines += [f"{k}: {v}" for k, v in headers]
        if body is not None and "content-length" not in names:
            lines.append(f"Content-Length: {len(body)}")
        sock.sendall("\r\n".join(lines).encode("latin-1") + b"\r\n\r\n")
        try:
            sock.sendall(body or b"")
        except OSError:
            pass  # refused before it was all sent: the answer is still there
        response = http.client.HTTPResponse(sock, method=method)
        response.begin()
        return response.status, response.getheaders(), response.read()


class Check:
    def __init__(self, work: Path, fake_ip):
        self.work, self.fake_ip = work, fake_ip
        self.began = datetime.now(timezone.utc).replace(microsecond=0)
        self.steps, self.findings, self.allowed, self.noted = 0, [], Counter(), Counter()
        self.examples = {}
        self.refusals = {"python": set(), "go": set()}
        self.asked_read = 0

    def note(self, what, example):
        self.noted[what] += 1
        self.examples.setdefault(what, str(example)[:500])

    def finding(self, step, what, python, go):
        self.findings.append((step, what, _short(python), _short(go)))

    def times(self, text):
        def check(match):
            stamp = datetime.strptime(match.group(0), "%Y-%m-%d %H:%M:%S").replace(tzinfo=timezone.utc)
            return "<time>" if self.began <= stamp <= datetime.now(timezone.utc) else match.group(0)
        return TIME.sub(check, text)

    def scenario(self, **values):
        status = raw(self.fake_ip, "POST", "/_control", json.dumps({"bk": "normal", "sets": "confident", "ai": "ok", **values}).encode(), port=80)[0]
        assert status == 200

    def asked(self, backends):
        """What the stand-ins were asked since the last call, per backend."""
        path = self.work / "state" / "asked.jsonl"
        lines = path.read_text().splitlines() if path.exists() else []
        new, self.asked_read = lines[self.asked_read:], len(lines)
        out = {b.label: [] for b in backends}
        by_ip = {b.ip: b.label for b in backends}
        for line in new:
            record = json.loads(line)
            out[by_ip[record.pop("from")]].append(json.dumps(record, sort_keys=True))
        return {k: sorted(v) for k, v in out.items()}

    def compare_asked(self, step, backends):
        asked = self.asked(backends)
        python, go = asked["python"], asked["go"]
        if python == go:
            return
        a, b = [json.loads(x) for x in python], [json.loads(x) for x in go]
        if len(a) != len(b):
            return self.finding(step, f"asked outside {len(a)} times by Python, {len(b)} by Go", a, b)
        differences = {}
        for x, y in zip(a, b):
            for where, p, g in _differences(x, y):
                differences.setdefault(where, (p, g))
        for where, (p, g) in differences.items():
            self.finding(step, f"request to a service: {where}", p, g)

    def answer(self, backend, status, pairs, body):
        folder, headers = backend.data, {}
        for name, value in pairs:
            name = name.lower()
            if name not in IGNORED_HEADERS:
                headers[name] = f"{headers[name]} | {value}" if name in headers else value
        kind = headers.get("content-type", "")
        for name in ("location",):
            if name in headers:
                headers[name] = folder.normalize(headers[name])
        if kind.startswith("application/json") and body:
            if headers.pop("content-length", str(len(body))) != str(len(body)):
                headers["content-length"] = "wrong"
            value = json.loads(body)
            value = json.loads(self.times(folder.normalize(json.dumps(value, ensure_ascii=False))))
            return {"status": status, "headers": headers, "json": value}
        if kind.startswith("multipart/byteranges"):
            boundary = kind.split("boundary=")[-1].encode()
            body = body.replace(boundary, b"B")
            headers["content-type"] = "multipart/byteranges"
        if status == 500:
            headers.pop("content-length", None)
        text = body.decode() if len(body) < 300 and body.isascii() else f"<{len(body)} bytes {hashlib.sha256(body).hexdigest()[:20]}>"
        return {"status": status, "headers": headers, "text": text}

    def judge(self, step, request, python, go, raw_python, raw_go):
        for label, answer in (("python", python), ("go", go)):
            value = answer.get("json")
            detail = value.get("detail") if isinstance(value, dict) else None
            if answer["status"] >= 400:
                self.refusals[label].add((answer["status"], detail if isinstance(detail, str) else
                                          "<pydantic>" if detail else answer.get("text")))
        if step in ALLOWED:
            number, p_status, g_status, p_text, g_text = ALLOWED[step]
            seen = [(python["status"], p_status), (go["status"], g_status)]
            fits = (python != go and python["status"] == p_status and go["status"] == g_status
                    and (p_text is None or p_text in json.dumps(python, ensure_ascii=False))
                    and (g_text is None or g_text in json.dumps(go, ensure_ascii=False)))
            if fits:
                self.allowed[number] += 1
            else:
                self.finding(step, f"not the allowed difference {number} {seen} {request}", python, go)
            return
        if python == go:
            return
        if (python["status"] == go["status"] == 422 and "json" in python and "json" in go
                and isinstance(python["json"].get("detail"), list) and isinstance(go["json"].get("detail"), str)
                and python["headers"] == go["headers"]):
            self.allowed[2] += 1
            return
        a, b = _comparable(python), _comparable(go)
        if a[0] != b[0]:
            self.allowed[3] += 1
            self.note("difference 3, the two texts", f"{raw_python[:300]!r} / {raw_go[:300]!r}")
        a, b = a[1], b[1]
        if json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True):
            return
        if a == b and _numbers_only(a, b):
            self.note("a whole number written 1 by Go and 1.0 by Python, or the other way round", f"step {step!r} {request}")
            return
        where = "; ".join(f"{w}: {_short(p, 160)} / {_short(g, 160)}" for w, p, g in list(_differences(a, b))[:6])
        self.finding(step, f"{request} -> {where}", python, go)


def _comparable(answer):
    """(whether the Brickognize text was replaced, the answer with it replaced)."""
    text = json.dumps(answer, ensure_ascii=False, sort_keys=True)
    value = json.loads(text)
    replaced = [False]

    def walk(v):
        if isinstance(v, dict):
            return {k: walk(x) for k, x in v.items()}
        if isinstance(v, list):
            return [walk(x) for x in v]
        if isinstance(v, str) and "Brickognize request failed: " in v:
            replaced[0] = True
            return BRICKOGNIZE_FAILED.sub(r"\1<technical>", v)
        return v

    value = walk(value)
    return (json.dumps(value, sort_keys=True) != text and replaced[0]) and text or "", value


def _numbers_only(a, b):
    """Equal but for 1 against 1.0: never true against false or a string."""
    if isinstance(a, dict) and isinstance(b, dict):
        return a.keys() == b.keys() and all(_numbers_only(a[k], b[k]) for k in a)
    if isinstance(a, list) and isinstance(b, list):
        return len(a) == len(b) and all(map(_numbers_only, a, b))
    if isinstance(a, bool) or isinstance(b, bool):
        return a is b
    return a == b


def _differences(a, b, where="$"):
    if isinstance(a, dict) and isinstance(b, dict):
        for key in sorted(a.keys() | b.keys()):
            yield from _differences(a.get(key, "<missing>"), b.get(key, "<missing>"), f"{where}.{key}")
    elif isinstance(a, list) and isinstance(b, list) and len(a) == len(b):
        for i, (x, y) in enumerate(zip(a, b)):
            yield from _differences(x, y, f"{where}[{i}]")
    elif type(a) is not type(b) or a != b:
        yield where, a, b


def _short(value, limit=400):
    text = value if isinstance(value, str) else json.dumps(value, ensure_ascii=False, sort_keys=True)
    return text if len(text) <= limit else text[:limit] + "..."


def multipart(parts, boundary="contractboundary"):
    """parts: (name, filename or None, data) -> (content type, body)."""
    body = b""
    for name, filename, data in parts:
        disposition = f'form-data; name="{name}"' if name is not None else "form-data"
        if filename is not None:
            disposition += f'; filename="{filename}"'
        body += f"--{boundary}\r\nContent-Disposition: {disposition}\r\n".encode()
        if filename is not None:
            body += b"Content-Type: application/octet-stream\r\n"
        body += b"\r\n" + (data if isinstance(data, bytes) else data.encode()) + b"\r\n"
    return f"multipart/form-data; boundary={boundary}", body + f"--{boundary}--\r\n".encode()


class Session:
    def __init__(self, check: Check, backends):
        self.check, self.backends = check, backends
        self.photos = check.work / "photos"
        self.last = None

    def call(self, step, method, path, body=None, headers=(), content_type="application/json", **kwargs):
        """The same request to both; returns Python's JSON."""
        if body is not None and not isinstance(body, bytes):
            body = json.dumps(body).encode()
        headers = list(headers)
        if body is not None and content_type:
            headers.append(("Content-Type", content_type))
        answers, bodies = [], []
        for backend in self.backends:
            target = backend.data.real(path) if "U" in path else path
            status, pairs, data = raw(backend.ip, method, target, body, headers)
            answers.append(self.check.answer(backend, status, pairs, data))
            bodies.append(data)
        self.check.steps += 1
        self.check.judge(step, f"{method} {path}", *answers, *bodies)
        if step in ALLOWED:
            self.check.asked(self.backends)  # a listed difference may ask differently
        else:
            self.check.compare_asked(step, self.backends)
        python = answers[0]
        self.go_status = answers[1]["status"]
        self.status = python["status"]
        return python.get("json")

    def upload(self, step, project, photo, kind=None, filename=None, **more):
        data = (self.photos / photo).read_bytes()
        parts = [("file", filename if filename is not None else photo, data)]
        if kind is not None:
            parts.append(("kind", None, kind))
        content_type, body = multipart(parts)
        return self.call(step, "POST", f"/api/projects/{project}/photos", body, content_type=content_type, **more)

    def identify(self, step, *photos, names=None):
        parts = [("files", (names or photos)[i], (self.photos / p).read_bytes()) for i, p in enumerate(photos)]
        content_type, body = multipart(parts)
        return self.call(step, "POST", "/api/sets/identify", body, content_type=content_type)

    def command(self, step, *args):
        """The catalog import: each backend's own command."""
        out = []
        for backend in self.backends:
            if backend.label == "python":
                command = ["python", "/app/scripts/import_rebrickable.py", *args]
            else:
                command = ["brick-tidy", "import-catalog", *args]
            out.append(backend.command(*command))
        self.check.steps += 1
        (p_code, p_out, p_err), (g_code, g_out, g_err) = out
        if bool(p_code) != bool(g_code) or (not p_code and p_out != g_out):
            self.check.finding(step, "the command", f"exit {p_code} {p_out} {p_err[-300:]}", f"exit {g_code} {g_out} {g_err[-300:]}")
        elif p_code:
            self.check.note(f"command refused by both ({step})", f"Python: {p_err.strip().splitlines()[-1]} / Go: {g_err.strip()[-200:]}")
        return p_code

    def catalog(self, files):
        for backend in self.backends:
            write_catalog(backend.data.path / "rebrickable", files)

    def dump(self, folder: Folder):
        conn = sqlite3.connect(folder.path / "brick_tidy.sqlite3")
        out = {"schema": sorted(" ".join(sql.split()) for (sql,) in conn.execute("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL")),
               "journal_mode": conn.execute("PRAGMA journal_mode").fetchone()[0],
               "integrity": conn.execute("PRAGMA integrity_check").fetchone()[0],
               "foreign keys": conn.execute("PRAGMA foreign_key_check").fetchall()}
        tables = [t for (t,) in conn.execute("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")]
        for table in tables:
            cursor = conn.execute(f"SELECT * FROM {table} ORDER BY rowid")
            columns = [c[0] for c in cursor.description]
            rows = []
            for row in cursor:
                record = {}
                for column, value in zip(columns, row):
                    if column in ("bbox", "candidates", "part_nums") and value is not None:
                        value = json.loads(value)
                    record[column] = value
                text = self.check.times(folder.normalize(json.dumps(record, ensure_ascii=False)))
                rows.append(json.loads(text))
            out[table] = rows
        conn.close()
        files = []
        for path in sorted(folder.path.rglob("*")):
            relative = path.relative_to(folder.path).as_posix()
            if relative.startswith(("rebrickable", "brick_tidy.sqlite3")):
                continue
            mode = oct(path.stat().st_mode & 0o777)
            digest = "" if path.is_dir() else hashlib.sha256(path.read_bytes()).hexdigest()[:20]
            files.append((relative, mode, digest))
        # by the numbers of the random names, which are the same in both folders only in the order they appeared
        out["files"] = sorted([folder.normalize(r), m, d] for r, m, d in files)
        return out

    def compare_disk(self, step):
        python, go = (self.dump(b.data) for b in self.backends)
        self.check.steps += 1
        counts = {t: len(python[t]) for t in python if isinstance(python[t], list) and t not in ("schema", "foreign keys")}
        for key in sorted(python.keys() | go.keys()):
            a = _comparable({"v": python.get(key)})[1]["v"]
            b = _comparable({"v": go.get(key)})[1]["v"]
            if json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True):
                continue
            if a == b and _numbers_only(a, b):
                self.check.note(f"stored 1 against 1.0 in {key}", step)
                continue
            differences = list(_differences(a, b))
            self.check.finding(step, f"{key}: {len(differences)} differences", [(w, p) for w, p, _ in differences[:4]],
                               [(w, g) for w, _, g in differences[:4]])
        print(f"   {step}: {', '.join(f'{k} {v}' for k, v in counts.items())}")


def fix_times(backends):
    """The same modification time for all photos and crops, so that their ETag and Last-Modified can be compared."""
    for backend in backends:
        for folder in ("photos", "crops"):
            for path in (backend.data.path / folder).rglob("*"):
                os.utime(path, (1_700_000_000, 1_700_000_000.25))


def static_steps(s: Session, photo_url, crop_url):
    fix_times(s.backends)
    frontend = [p.relative_to(s.check.root / "frontend").as_posix() for p in sorted((s.check.root / "frontend").rglob("*")) if p.is_file()]
    for name in frontend:
        s.call(f"static {name}", "GET", "/" + name)
    for url in (photo_url, crop_url, "/", "/index.html", "/app.js"):
        s.call(f"GET {url}", "GET", url)
        s.call("HEAD", "HEAD", url)
        etags = []
        for backend in s.backends:
            headers = {k.lower(): v for k, v in raw(backend.ip, "HEAD", backend.data.real(url))[1]}
            etags.append((headers.get("etag"), headers.get("last-modified")))
        etag, modified = etags[0]
        if etag is None:
            s.check.finding(f"ETag of {url}", "no ETag", etags[0], etags[1])
            continue
        for step, headers in [
            ("304 by ETag", [("If-None-Match", etag)]), ("304 weak", [("If-None-Match", "W/" + etag)]),
            ("304 one of two", [("If-None-Match", f'"x", {etag}')]), ("another ETag", [("If-None-Match", '"x"')]),
            ("304 by date", [("If-Modified-Since", modified)]), ("older date", [("If-Modified-Since", "Mon, 01 Jan 2001 00:00:00 GMT")]),
            ("bad date", [("If-Modified-Since", "yesterday")]), ("range", [("Range", "bytes=0-9")]), ("range open", [("Range", "bytes=10-")]),
            ("range from the end", [("Range", "bytes=-7")]), ("range past the end", [("Range", "bytes=99999999-")]),
            ("range with If-Range", [("Range", "bytes=0-3"), ("If-Range", etag)]),
            ("range with an old If-Range", [("Range", "bytes=0-3"), ("If-Range", '"x"')]),
            ("If-Match that fails", [("If-Match", '"x"')]), ("If-Unmodified-Since", [("If-Unmodified-Since", "Mon, 01 Jan 2001 00:00:00 GMT")]),
            ("query", []), ("gzip asked", [("Accept-Encoding", "gzip, br")]),
        ]:
            s.call(step, "GET", url + ("?v=3" if step == "query" else ""), headers=headers)
    s.call("malformed Range", "GET", "/app.js", headers=[("Range", "bytes=abc")])
    s.call("range of another unit", "GET", "/app.js", headers=[("Range", "lines=0-1")])
    s.call("two ranges", "GET", "/app.js", headers=[("Range", "bytes=0-1,5-6")])
    for path in ("/nothing", "/media/photos/", "/media/photos", "/media/crops/1", "/media/crops/1/", "/media/photos/1/nothing.jpg",
                 "/media/brick_tidy.sqlite3", "/media/photos/../brick_tidy.sqlite3", "/media/photos/%2e%2e/brick_tidy.sqlite3",
                 "/media/photos/..%2fbrick_tidy.sqlite3", "/../../etc/passwd", "/%2e%2e/%2e%2e/etc/passwd", "/brick_tidy.sqlite3",
                 "/theme", "/theme/", "/theme?x=1", "//theme", "/app.js/", "/index.html/x", "/./app.js", "/theme//theme.css",
                 "/%61pp.js", "/api", "/api/", "/api/nothing", "/api/projects/", "/api/status/", "/api/sets/10696%2F1",
                 "/api/projects/1/photos/", "/docs", "/openapi.json", "/redoc", "/app.js%00", "/" + "a" * 300):
        s.call(f"path {path[:40]}", "GET", path)
    s.call("out of the folder and back", "GET", "/media/photos/../photos/" + photo_url.removeprefix("/media/photos/"))
    for method, path in [("POST", "/"), ("POST", "/app.js"), ("PUT", "/api/projects"), ("DELETE", "/api/status"), ("HEAD", "/api/status"),
                         ("GET", "/api/detections/1/confirm"), ("PATCH", "/api/projects/1"), ("OPTIONS", "/api/projects"),
                         ("OPTIONS", "/"), ("POST", "/api/nothing"), ("GET", "/api/sets/identify"), ("DELETE", "/api/sets/identify"),
                         ("POST", "/api/status"), ("HEAD", "/nothing"), ("PUT", photo_url)]:
        s.call(f"{method} {path}", method, path)


def request_steps(s: Session):
    """Ids, parameters and bodies that are refused, and the odd ones that aren't."""
    for theme in ("aurora", "light", "pastel", "Aurora", "neon", "", None):
        s.call(f"viewer {theme}", "GET", "/api/viewer", headers=[("X-Hub-Theme", theme)] if theme is not None else [])
    for value in ("abc", "1.5", "1.0", "1_000", "%201%20", "+1", "-1", "0", "01", "1e2", "%D9%A1", "99999999999999999999"):
        for method, path in [("GET", f"/api/projects/{value}"), ("POST", f"/api/detections/{value}/reject")]:
            if value in ("1.0", "01", "+1", "%201%20") and method == "POST":
                continue  # an existing detection
            s.call(f"id {value}", method, path)
    for path in ("/api/projects/7777", "/api/projects/7777/inventory", "/api/projects/7777/missing", "/api/projects/7777/parts",
                 "/api/projects/7777/detections", "/api/projects/7777/photos", "/api/projects/7777/detections?status=nope",
                 "/api/projects/7777/photos?kind=nope"):
        s.call(f"no project {path[-30:]}", "GET", path)
    s.call("no project to delete", "DELETE", "/api/projects/7777")
    s.call("no part to delete", "DELETE", "/api/projects/7777/parts/1")
    s.call("part id not a number", "DELETE", "/api/projects/1/parts/x")
    s.call("no project for a part", "POST", "/api/projects/7777/parts", {"part_num": "3001", "color_id": 4})
    s.call("no detection", "POST", "/api/detections/7777/confirm", {"part_num": "3001", "color_id": 4})
    s.call("no detection to reject", "POST", "/api/detections/7777/reject")
    bad = [b"", b"{", b"[]", b"null", b'"x"', b"5", b"{}", b'{"set_num": ""}', b'{"set_num": 1000}', b'{"set_num": null}',
           b'{"set_num": ["1000"]}', b'{"SET_NUM": "1000"}', b'{"set_num": "1000", "name": 5}', b'{"set_num": "1000"} x', b"\xff\xfe{}", b'{"set_num": "\x80"}']
    for i, body in enumerate(bad):
        s.call(f"create refused {i}", "POST", "/api/projects", body)
    for content_type in ("text/plain", "application/x-www-form-urlencoded", None, "application/problem", "multipart/form-data"):
        s.call(f"create as {content_type}", "POST", "/api/projects", b'{"set_num": "7777"}', content_type=content_type)
    for content_type in ("application/json; charset=utf-8", "APPLICATION/JSON", "application/merge-patch+json"):
        s.call(f"create as {content_type}", "POST", "/api/projects", b'{"set_num": "7777"}', content_type=content_type)
    s.call("create with a BOM", "POST", "/api/projects", b'\xef\xbb\xbf{"set_num": "7777"}')
    part_bodies = [{}, {"part_num": "3001"}, {"color_id": 4}, {"part_num": "", "color_id": 4}, {"part_num": 3001, "color_id": 4},
                   {"part_num": "3001", "color_id": None}, {"part_num": "3001", "color_id": 4.5}, {"part_num": "3001", "color_id": [4]},
                   {"part_num": "3001", "color_id": 4, "quantity": 0}, {"part_num": "3001", "color_id": 4, "quantity": -1},
                   {"part_num": "3001", "color_id": 4, "quantity": None}, {"part_num": "3001", "color_id": 4, "quantity": 1.5}]
    for i, body in enumerate(part_bodies):
        s.call(f"confirm refused {i}", "POST", "/api/detections/7777/confirm", body)
        s.call(f"part refused {i}", "POST", "/api/projects/1/parts", body)
    for i, body in enumerate([{"source": "shop"}, {"source": None}, {"source": "Build"}]):
        s.call(f"source refused {i}", "POST", "/api/projects/1/parts", {"part_num": "3001", "color_id": 4, **body})
    s.call("quantity beyond 64 bits, no project", "POST", "/api/projects/7777/parts", b'{"part_num": "a", "color_id": 1e30}')
    s.call("color beyond 64 bits", "POST", "/api/projects/1/parts", b'{"part_num": "a", "color_id": 100000000000000000000}')
    s.call("not UTF-8 in a string", "POST", "/api/projects", b'{"set_num": "\xff"}')
    s.call("number as string", "POST", "/api/detections/7777/confirm", {"part_num": "3001", "color_id": "5"})
    s.call("JSON body over 1 MiB", "POST", "/api/detections/7777/confirm", {"part_num": "a" * (1 << 20), "color_id": 1})
    s.call("NaN in a body", "POST", "/api/detections/7777/confirm", b'{"part_num": "a", "color_id": NaN}')
    for query in ("", "?q", "?q=", "?q=1000", "?q=1000-1", "?q=%201000%20", "?q=house", "?q=HOUSE", "?q=Z%C3%BCrich", "?q=z%C3%9Crich",
                  "?q=%25", "?q=_", "?q=100%25_", "?q=40", "?q=small+set", "?q=a&q=Zz", "?q=%zz", "?q=;", "?x=1&q=Tram", "?Q=a",
                  "?q=" + "x" * 500, "?q=%27%3B--", "?q=%00", "?q=%FF"):
        s.call(f"search {query[:30]}", "GET", "/api/sets" + query)
    for num in ("1000", "1000-1", "1000-2", "2000", "3000-1", "%204000%20", "nope", "Z%C3%BCrich", "1000-9"):
        s.call(f"set {num}", "GET", f"/api/sets/{num}")
    s.call("status", "GET", "/api/status")
    s.call("colors", "GET", "/api/colors")


def form_steps(s: Session, project):
    """Forms a browser doesn't send, and uploads that are refused."""
    photo = (s.photos / "one.jpg").read_bytes()
    url = f"/api/projects/{project}/photos"

    def form(step, parts, path=url, content_type=None, body=None):
        kind, made = multipart(parts)
        s.call(step, "POST", path, made if body is None else body, content_type=content_type or kind)

    for path, field in ((url, "file"), ("/api/sets/identify", "files")):
        form(f"{field}: no file field", [("other", "a.jpg", photo)], path)
        form(f"{field}: text instead", [(field, None, "hello")], path)
        form(f"{field}: empty text", [(field, None, "")], path)
        form(f"{field}: empty input", [(field, "", b"")], path)
        s.call(f"{field}: no body", "POST", path)
        s.call(f"{field}: JSON", "POST", path, {"a": 1})
        s.call(f"{field}: urlencoded", "POST", path, b"file=abc", content_type="application/x-www-form-urlencoded")
        form(f"{field}: no boundary", [], path, content_type="multipart/form-data", body=b"abc")
        form(f"{field}: not the boundary", [], path, content_type="multipart/form-data; boundary=abc", body=b"hello")
        form(f"{field}: empty body", [], path, body=b"")
        form(f"{field}: only the end", [], path)
        form(f"{field}: too many fields", [(f"x{i}", None, "1") for i in range(1001)], path)
        form(f"{field}: too many files", [(f"x{i}", "a.jpg", b"1") for i in range(1001)], path)
        form(f"{field}: a field over 1 MiB", [("x", None, "a" * (1 << 20 | 1))], path)
    for step, filename in [("gif ending", "a.gif"), ("heic ending", "a.HEIC"), ("two endings", "a.jpg.txt"), ("odd ending", "a.<b>&é")]:
        form(step, [("file", filename, photo)])
    form("kind wrong", [("file", "a.jpg", photo), ("kind", None, "shelf")])
    form("kind wrong and no file", [("kind", None, "shelf")])
    form("kind wrong, no project", [("file", "a.jpg", photo), ("kind", None, "Build")], "/api/projects/7777/photos")
    form("kind as a file", [("file", "a.jpg", photo), ("kind", "k.txt", b"build")])
    form("upload: no project", [("file", "a.jpg", photo)], "/api/projects/7777/photos")
    form("upload: no project, wrong ending", [("file", "a.gif", photo)], "/api/projects/7777/photos")
    form("upload: project not a number", [("file", "a.jpg", photo)], "/api/projects/abc/photos")
    for name in ("cut-header.jpg", "not-an-image.jpg", "zero.jpg"):
        form(f"upload {name}", [("file", name, (s.photos / name).read_bytes())])


def half_sent(s: Session, project):
    """The phone leaves: in the middle of the photo (nothing is kept), and after it (the photo is saved)."""
    kind, body = multipart([("file", "gone.jpg", (s.photos / "four.jpg").read_bytes())])
    for backend in s.backends:
        for part, linger in ((body[: len(body) // 2], 0.3), (body, 0.05)):
            sock = socket.create_connection((backend.ip, 8080), timeout=30)
            sock.sendall(f"POST /api/projects/{project}/photos HTTP/1.1\r\nHost: brick.test\r\nContent-Type: {kind}\r\n"
                         f"Content-Length: {len(body)}\r\n\r\n".encode() + part)
            time.sleep(linger)
            sock.close()
            time.sleep(3)
    s.check.steps += 1
    s.check.compare_asked("the phone leaves", s.backends)
    s.call("photos after the phone left", "GET", f"/api/projects/{project}/photos")
    s.compare_disk("after the phone left")


def at_once(s: Session, project):
    """Two people upload at the same time."""
    kind, body = multipart([("file", "one.jpg", (s.photos / "one.jpg").read_bytes())])
    results = {}
    for backend in s.backends:
        out = []
        threads = [threading.Thread(target=lambda: out.append(raw(backend.ip, "POST", f"/api/projects/{project}/photos", body,
                                                                 [("Content-Type", kind)])[0])) for _ in range(2)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        results[backend.label] = sorted(out)
    s.check.steps += 1
    if results["python"] != [201, 201] or results["go"] != [201, 201]:
        s.check.finding("two uploads at once", "status", results["python"], results["go"])
    s.check.compare_asked("two uploads at once", s.backends)
    s.call("photos after two at once", "GET", f"/api/projects/{project}/photos")


def review(s: Session, project):
    """Confirms and rejects the project's detections."""
    found = s.call("pending detections", "GET", f"/api/projects/{project}/detections?status=pending") or []
    for i, d in enumerate(found[:8]):
        suggestion = d["suggestion"] or {"part_num": "3005", "color_id": 4}
        body = {"part_num": suggestion["part_num"], "color_id": suggestion["color_id"]}
        if i % 4 == 0:
            s.call("confirm", "POST", f"/api/detections/{d['id']}/confirm", body)
        elif i % 4 == 1:
            s.call("confirm two", "POST", f"/api/detections/{d['id']}/confirm", {**body, "quantity": 2.0, "extra": 1})
            s.call("confirm again", "POST", f"/api/detections/{d['id']}/confirm", {**body, "quantity": 3})
        elif i % 4 == 2:
            s.call("reject", "POST", f"/api/detections/{d['id']}/reject")
        else:
            s.call("confirm then", "POST", f"/api/detections/{d['id']}/confirm", body)
            s.call("reject after confirm", "POST", f"/api/detections/{d['id']}/reject", {"ignored": True})
    for status in ("pending", "confirmed", "rejected"):
        s.call(f"detections {status}", "GET", f"/api/projects/{project}/detections?status={status}")
    for query in ("", "?status=", "?status=nope", "?status=Pending", "?status=nope&status=pending"):
        s.call(f"detections {query}", "GET", f"/api/projects/{project}/detections{query}")
    for query in ("", "?kind=build", "?kind=pile", "?kind=", "?kind=nope"):
        s.call(f"photos {query}", "GET", f"/api/projects/{project}/photos{query}")
    for view in ("", "/inventory", "/missing", "/parts"):
        s.call(f"project{view}", "GET", f"/api/projects/{project}{view}")
    s.call("projects", "GET", "/api/projects")


def session_none(s: Session):
    """AI off, on empty folders."""
    s.check.scenario()
    for path in ("/api/status", "/api/colors", "/api/sets?q=1", "/api/sets/1000-1", "/api/projects", "/"):
        s.call(f"empty {path}", "GET", path)
    s.call("create without a catalog", "POST", "/api/projects", {"set_num": "1000"})
    s.command("import without files")
    files = catalog_files()
    s.catalog(files)
    s.command("import")
    s.compare_disk("after the import")
    for step, broken in [("broken quoting", {"parts": 'part_num,name,part_cat_id\n1,"a\n'}), ("no column", {"colors": "nothing\n1\n"}),
                         ("not UTF-8", None), ("an empty quantity", {"inventory_parts": "inventory_id,part_num,color_id,quantity,is_spare,img_url\n1,a,1,,f,\n"}),
                         ("too few fields", {"inventories": "id,version,set_num\n1\n"})]:
        s.catalog({**files, **(broken or {})})
        if broken is None:
            for backend in s.backends:
                (backend.data.path / "rebrickable" / "parts.csv").write_bytes(b"part_num,name,part_cat_id\n1,\xff,1\n")
        s.command(f"import: {step}")
        s.compare_disk(f"after import: {step}")
    s.catalog(files)
    s.command("import again", "--dir", "/data/rebrickable")
    cdn = s.check.work / "state" / "cdn"
    write_catalog(cdn, files, gzipped=tuple(files))
    for backend in s.backends:
        write_catalog(backend.data.path / "rebrickable", {})
    s.command("import --download", "--download")
    s.check.compare_asked("import --download", s.backends)
    s.compare_disk("after the download")
    (cdn / "sets.csv.gz").unlink()
    s.command("import --download, one file gone", "--download")
    s.check.asked(s.backends)
    s.compare_disk("after the broken download")
    s.catalog(files)
    request_steps(s)

    s.call("create", "POST", "/api/projects", {"set_num": "1000"})
    s.call("create named", "POST", "/api/projects", {"set_num": " 1000-1 ", "name": "Häuschen <&> \"x\""})
    s.call("create with null name", "POST", "/api/projects", {"set_num": "4000", "name": None, "other": 1})
    s.call("create with empty name", "POST", "/api/projects", {"set_num": "4000-1", "name": ""})
    s.call("create with the odd colour", "POST", "/api/projects", {"set_num": "3000"})
    for num in ("2000", "nope", "  ", "1000-1-1", "<b>"):
        s.call(f"no inventory {num}", "POST", "/api/projects", {"set_num": num})
    s.call("half a surrogate pair", "POST", "/api/projects", b'{"set_num": "1000", "name": "a\\ud800b"}')
    for backend in s.backends:  # the extra project of one side goes again, and its number with it
        conn = sqlite3.connect(backend.data.path / "brick_tidy.sqlite3")
        conn.execute("DELETE FROM projects WHERE id > 5")
        conn.execute("UPDATE sqlite_sequence SET seq = 5 WHERE name = 'projects'")
        conn.commit()
        conn.close()
    for view in ("", "/inventory", "/missing", "/parts", "/detections", "/photos"):
        s.call(f"new project{view}", "GET", f"/api/projects/1{view}")

    for i, body in enumerate([{"part_num": "3001", "color_id": 4}, {"part_num": "3001", "color_id": 4, "quantity": 20, "source": "found"},
                              {"part_num": "3005", "color_id": 4, "quantity": 1e0, "source": "build"}, {"part_num": "unknown", "color_id": -5},
                              {"part_num": "3626", "color_id": 14}]):
        s.call(f"add part {i}", "POST", "/api/projects/1/parts", body)
    s.call("parts", "GET", "/api/projects/1/parts")
    s.call("inventory", "GET", "/api/projects/1/inventory")
    s.call("delete part", "DELETE", "/api/projects/1/parts/4")
    s.call("delete part again", "DELETE", "/api/projects/1/parts/4")
    s.call("delete part of another project", "DELETE", "/api/projects/2/parts/1")
    s.call("missing", "GET", "/api/projects/1/missing")

    for i, (photo, kind) in enumerate([("four.jpg", None), ("eight.jpg", "pile"), ("five.png", "build"), ("three.webp", "pile"),
                                       ("exif.jpg", None), ("empty.jpg", ""), ("cut.jpg", None)]):
        s.upload(f"upload {photo}", 1, photo, kind)
    s.upload("upload without an ending", 1, "one.jpg", filename="photo")
    s.upload("upload with a path and capitals", 1, "one.jpg", filename="C:\\\\x\\\\Foto.JPEG")
    s.upload("upload with a hidden name", 1, "one.jpg", filename=".png")
    s.upload("upload a PNG named .jpg", 2, "five.png", filename="really-png.jpg")
    for mode in ("500", "reset", "html", "redirect", "no-items"):
        s.check.scenario(bk=mode)
        s.upload(f"upload, Brickognize {mode}", 2, "four.jpg" if mode == "500" else "one.jpg")
    s.check.scenario()
    content_type, body = multipart([("kind", None, "shelf"), ("file", "not-an-image.jpg", b"x"), ("kind", None, "pile"),
                                    ("file", "one.jpg", (s.photos / "one.jpg").read_bytes())])
    s.call("upload: fields twice, the last counts", "POST", "/api/projects/2/photos", body, content_type=content_type)
    form_steps(s, 1)
    s.compare_disk("after the uploads")
    half_sent(s, 4)
    at_once(s, 4)
    review(s, 1)
    review(s, 2)
    s.identify("identify one", "one.jpg")
    s.identify("identify three", "one.jpg", "five.png", "three.webp", names=["a", "B.PNG", "c.webp"])
    s.identify("identify four", "one.jpg", "one.jpg", "one.jpg", "one.jpg")
    for mode in ("unsure", "unknown", "six", "no-items", "500", "reset", "html", "redirect"):
        s.check.scenario(sets=mode)
        s.identify(f"identify, Brickognize {mode}", "one.jpg")
    s.check.scenario()
    s.identify("identify no image", "not-an-image.jpg")
    s.identify("identify no image, AI off", "zero.jpg")
    s.check.scenario(sets="null-score")
    s.identify("identify: a null score", "one.jpg")
    s.check.scenario(sets="list")
    s.identify("identify: Brickognize answers a list", "one.jpg")
    s.check.scenario()
    s.call("delete project", "DELETE", "/api/projects/2")
    s.call("delete project again", "DELETE", "/api/projects/2")
    s.call("projects after delete", "GET", "/api/projects")
    s.compare_disk("after session without AI")
    photos = s.call("photos for the static files", "GET", "/api/projects/1/photos")
    photo = next(p for p in photos if p["detections"])
    static_steps(s, photo["url"], photo["detections"][0]["crop_url"])
    # last: the odd colour and the word for a number
    s.upload("upload: a colour that is no colour", 5, "one.jpg", filename="odd.jpg")
    s.call("detections: a colour that is no colour", "GET", "/api/projects/5/detections")
    s.compare_disk("with a colour that is no colour")  # also numbers the files of the upload Python didn't answer
    s.call("delete the odd project", "DELETE", "/api/projects/5")
    s.catalog({**files, "sets": files["sets"] + '"5555-1","A word","word","1","1",""\n'})
    s.command("import a word")
    s.call("a word where a number belongs", "GET", "/api/sets/5555-1")
    s.catalog(files)
    s.command("import back")


def session_ai(s: Session, ai, label):
    """Brickognize unsure, down or wrong, and the AI asked."""
    s.check.scenario(ai="ok")
    s.call(f"{label}: create", "POST", "/api/projects", {"set_num": "1000", "name": label})
    project = max(p["id"] for p in s.call(f"{label}: projects", "GET", "/api/projects"))
    s.upload(f"{label}: upload, AI ok", project, "eight.jpg")
    s.upload(f"{label}: upload again (cached part numbers)", project, "eight.jpg", "pile")
    s.check.scenario(rebrickable="500")
    s.upload(f"{label}: upload, Rebrickable down", project, "five.png")
    s.check.scenario(bk="500")
    s.upload(f"{label}: upload, Brickognize down", project, "four.jpg")
    for mode in ai:
        s.check.scenario(bk="500" if mode in ("401", "429", "bad", "length") else "reset" if mode == "reset" else "no-items", ai=mode)
        step = f"{label}: redirected" if mode == "redirect" and label == "claude" else f"{label}: upload, AI {mode}"
        if step == "claude: redirected":
            # Python follows the redirect, Go does not (17): asked with a set identification, which stores nothing
            s.check.scenario(sets="500", ai=mode)
            s.identify(step, "one.jpg")
            continue
        s.upload(step, project, "one.jpg")
        s.check.scenario(sets="unsure", ai=mode)
        s.identify(f"{label}: identify, AI {mode}", "one.jpg", "three.webp")
    for sets in ("confident", "unsure", "unknown", "500", "no-items"):
        s.check.scenario(sets=sets)
        s.identify(f"{label}: identify, Brickognize {sets}", "one.jpg", "exif.jpg", "cut.jpg")
    s.check.scenario()
    for name in ("not-an-image.jpg", "cut-header.jpg", "zero.jpg"):
        s.identify(f"{label}: identify {name}", name)
        s.check.scenario(sets="500")
        s.identify(f"{label}: identify {name}, Brickognize down", name)
        s.check.scenario()
    s.check.scenario(sets="unsure")
    s.identify("identify: a GIF named .jpg", "gif.jpg")
    s.identify("identify two pixels", "two-pixels.png")
    if label == "infomaniak":
        s.check.scenario(sets="unsure", ai="nan")
        s.identify("identify: AI answers NaN", "one.jpg")
    s.check.scenario()
    review(s, project)
    s.compare_disk(f"after the session with {label}")


def session_swapped(s: Session):
    """Each backend goes on with the other's data."""
    s.check.scenario()
    for path in ("/api/status", "/api/colors", "/api/sets?q=house", "/api/sets/1000", "/api/projects"):
        s.call(f"swapped {path}", "GET", path)
    projects = s.call("swapped projects", "GET", "/api/projects")
    urls = []
    for project in projects:
        pid = project["id"]
        for view in ("", "/inventory", "/missing", "/parts", "/detections", "/photos"):
            answer = s.call(f"swapped {pid}{view}", "GET", f"/api/projects/{pid}{view}")
            if view == "/photos":
                urls += [u for p in answer for u in [p["url"], *(d["crop_url"] for d in p["detections"])]]
    fix_times(s.backends)
    for url in urls:
        s.call("swapped picture", "GET", url)
    print(f"   swapped: {len(projects)} projects and {len(urls)} pictures read")
    s.call("swapped create", "POST", "/api/projects", {"set_num": "1000", "name": "after the swap"})
    newest = max(p["id"] for p in s.call("swapped newest", "GET", "/api/projects"))
    s.call("swapped add part", "POST", f"/api/projects/{newest}/parts", {"part_num": "3001", "color_id": 4})
    s.upload("swapped upload", newest, "eight.jpg")
    s.upload("swapped upload to an old project", 1, "four.jpg", "pile")
    review(s, newest)
    review(s, 1)
    s.check.scenario(bk="no-items")
    s.upload("swapped upload with the AI", 1, "one.jpg")
    s.check.scenario()
    s.call("swapped delete part", "DELETE", "/api/projects/1/parts/1")
    s.call("swapped delete", "DELETE", f"/api/projects/{newest}")
    s.call("swapped delete old", "DELETE", "/api/projects/3")
    s.call("swapped after", "GET", "/api/projects")
    s.compare_disk("after the swapped session")


def session_old_database(s: Session):
    """A database from before detections.color."""
    s.call("old database: detections", "GET", "/api/projects/1/detections")
    s.call("old database: photos", "GET", "/api/projects/1/photos")
    s.compare_disk("after the migration")
    s.upload("upload: two pixels", 1, "two-pixels.png")  # the last step: only Python stores it


def old_database(folder: Folder):
    conn = sqlite3.connect(folder.path / "brick_tidy.sqlite3")
    conn.execute("ALTER TABLE detections DROP COLUMN color")
    conn.commit()
    conn.close()


# Every refusal of both backends, as (status, what the detail or text says). Each must have been met by both.
REFUSALS = [
    (404, "Set not found"), (404, "Project not found"), (404, "Part not found"), (404, "Detection not found"), (404, "Not Found"),
    (405, "Method Not Allowed"), (422, "has no inventory"), (422, "Send at most 3 photos"), (422, "<pydantic>|: "),
    (415, "Unsupported image type"), (415, "Cannot read image"), (400, "Missing boundary in multipart."),
    (400, "Invalid multipart data.|Did not find CR|boundary"), (400, "Too many fields"), (400, "Too many files"),
    (400, "Part exceeded maximum size"), (400, "There was an error parsing the body"), (500, "Internal Server Error"),
]


def session(args):
    work, root = Path(args.work), Path(args.root)
    ip = run("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", f"{args.name}-fake").strip()
    check = Check(work, ip)
    check.root = root
    for _ in range(100):
        try:
            check.scenario()
            break
        except OSError:
            time.sleep(0.1)
    python = Backend("python", args.python_image, args.name, work, root)
    go = Backend("go", args.go_image, args.name, work, root)
    backends = [python, go]
    base = {"FAKE_IP": ip, "SSL_CERT_FILE": "/ca.pem", "BRICKOGNIZE_URL": "http://stand-in/predict/",
            "BRICKOGNIZE_SETS_URL": "http://stand-in/predict/sets/"}
    infomaniak = {"INFOMANIAK_AI_TOKEN": TOKEN, "INFOMANIAK_AI_PRODUCT_ID": PRODUCT, "REBRICKABLE_API_KEY": REBRICKABLE}
    claude = {"ANTHROPIC_API_KEY": ANTHROPIC, "ANTHROPIC_BASE_URL": "http://stand-in", "REBRICKABLE_API_KEY": REBRICKABLE,
              "CLAUDE_MODEL": "claude-invented-model", "CONFIDENCE_THRESHOLD": "0.75"}
    a, b = Folder(work / "data-a"), Folder(work / "data-b")

    def phase(title, folders, env, body):
        began, steps = time.time(), check.steps
        print(f"== {title}", flush=True)
        # "stand-in" in an address stands for the fake's
        env = {k: v.replace("stand-in", ip) for k, v in {**base, **env}.items()}
        try:
            for backend, folder in zip(backends, folders):
                backend.start(folder, env)
            body(Session(check, backends))
        finally:
            for backend in backends:
                if backend.data is not None:
                    backend.stop()
        print(f"   {check.steps - steps} steps, {time.time() - began:.0f} s", flush=True)

    # The frontend both serve is mounted from the repository; the images' own copies must be it
    listing = "cd /app/frontend && find . -type f | sort | xargs sha256sum"
    own = "".join(sorted(f"{hashlib.sha256(p.read_bytes()).hexdigest()}  ./{p.relative_to(root / 'frontend').as_posix()}\n"
                         for p in (root / "frontend").rglob("*") if p.is_file()))
    for label, image in (("python", args.python_image), ("go", args.go_image)):
        in_image = "".join(sorted(run("docker", "run", "--rm", "--network", "none", "--entrypoint", "sh", image, "-c",
                                      listing).splitlines(True)))
        check.steps += 1
        if in_image != own:
            check.finding(f"{label}'s frontend", "not the repository's", in_image, own)

    phase("AI off, fresh data", (a, b), {"AI_PROVIDER": "none"}, session_none)
    phase("Infomaniak and Rebrickable", (a, b), infomaniak, lambda s: session_ai(
        s, ["ok", "fenced", "bad-then-ok", "schema-bad", "bad", "length", "unexpected", "401", "403", "404", "429", "500",
            "reset", "redirect", "refuse-format", "ok"], "infomaniak"))
    phase("Claude", (a, b), claude, lambda s: session_ai(
        s, ["ok", "refusal", "length", "400", "401", "429", "500", "529", "plain-500", "reset", "redirect"], "claude"))
    phase("Swapped: each goes on with the other's data", (b, a), {**infomaniak, "AI_MODEL": "invented/model"}, session_swapped)
    for folder in (a, b):
        old_database(folder)
    phase("An older database", (a, b), {"AI_PROVIDER": "none"}, session_old_database)

    check.steps += 1
    exits = []
    for image in (args.python_image, args.go_image):
        done = subprocess.run(["docker", "run", "--rm", "--network", "none", "-e", "AI_PROVIDER=gemini", image],
                              capture_output=True, text=True, timeout=30)
        exits.append((done.returncode != 0, "AI_PROVIDER must be one of" in done.stdout + done.stderr))
    if exits[0] != exits[1]:
        check.finding("start with an unknown AI_PROVIDER", "refused, and says why", exits[0], exits[1])

    for label in ("python", "go"):
        log = (work / f"{label}.log").read_text()
        leaked = [line[:200] for line in log.splitlines() if any(x in line for x in SECRETS)]
        print(f"{label}.log: {len(log.splitlines())} lines, {len(leaked)} with a token, key or product ID")
        for line in leaked[:5]:
            check.finding(f"{label}'s log", "a secret", line if label == "python" else "", line if label == "go" else "")

    print("\n== Refusals met (Python, Go)")
    for status, text in REFUSALS:
        met = [any(s == status and re.search(text if "|" in text else re.escape(text), str(d)) for s, d in check.refusals[label])
               for label in ("python", "go")]
        print(f"  {status} {text:45} {'yes' if met[0] else 'NO':4} {'yes' if met[1] else 'NO'}")
    print("  413 (Go only, difference 14)                 -    yes" if any(s == 413 for s, _ in check.refusals["go"]) else "  413 NOT met")
    for label in ("python", "go"):
        other = sorted({f"{s} {str(d)[:80]}" for s, d in check.refusals[label]
                        if not any(s == status and re.search(t if "|" in t else re.escape(t), str(d)) for status, t in REFUSALS)})
        print(f"  other refusals of {label}: {other}")

    missing = sorted({str(n) for n, *_ in ALLOWED.values()} - {str(n) for n in check.allowed})
    print(f"\n== {check.steps} steps")
    print("allowed differences, by number: " + ", ".join(f"{n}: {c}" for n, c in sorted(check.allowed.items(), key=lambda kv: str(kv[0]))))
    print(f"allowed but never seen: {missing}")
    print(f"\n== Noted ({len(check.noted)}), not in ALLOWED")
    for what, count in sorted(check.noted.items()):
        print(f"- {what} ({count}x): {check.examples[what]}")
    print(f"\n== Unexpected differences: {len(check.findings)}")
    for i, (step, what, python_answer, go_answer) in enumerate(check.findings, 1):
        print(f"{i}. [{step}] {what}\n     Python: {python_answer}\n     Go:     {go_answer}")
    sys.exit(3 if check.findings else 0)


if __name__ == "__main__":
    command = sys.argv[1]
    if command == "photos":
        make_photos(Path(sys.argv[2]))
    elif command == "fakes":
        fakes(Path(sys.argv[2]))
    else:
        import argparse
        import http.client
        import subprocess

        parser = argparse.ArgumentParser()
        parser.add_argument("command")
        for option in ("--name", "--work", "--root", "--python-image", "--go-image"):
            parser.add_argument(option, required=True)
        session(parser.parse_args())

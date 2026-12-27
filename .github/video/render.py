#!/usr/bin/env python3
"""Render the Valkyrie video (docs/images/valkyrie.mp4) and its silent preview for the README.

On a development computer, from the repository root:
  pip install playwright pillow numpy scipy && python -m playwright install chromium   (and ffmpeg)
  python .github/screenshots/take_screenshots.py --url https://valkyrie.local --user admin --film /tmp/film
  python .github/video/render.py /tmp/film            # or: --still 9.5 11 … to look at single moments

The picture is film.html, the sound is music.py; nothing is downloaded and no samples are used.
"""
import argparse, functools, http.server, os, subprocess, sys, tempfile, threading
from concurrent.futures import ProcessPoolExecutor
from PIL import Image, ImageDraw
from playwright.sync_api import sync_playwright

HERE = os.path.dirname(os.path.abspath(__file__))
IMAGES = os.path.join(HERE, "..", "..", "docs", "images")
FPS, END = 30, 34
CUTS = [0, 4, 8, 12, 16, 20, 24, 28, 31, END]  # whole seconds, so every part starts on a frame

PREVIEW = [(9, 11.8), (13, 15.8), (17, 19.8)]  # seconds of the film shown in the README picture


class Files(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *a, assets="", **k):
        self.assets = assets
        super().__init__(*a, directory=HERE, **k)

    def translate_path(self, path):
        path = path.split("?")[0]
        return os.path.join(self.assets, os.path.basename(path)) if path.startswith("/assets/") else super().translate_path(path)

    def log_message(self, *a):
        pass


def open_page(p, port):
    b = p.chromium.launch(args=["--no-sandbox", "--no-proxy-server"])
    pg = b.new_page(viewport={"width": 1920, "height": 1080})
    pg.on("pageerror", lambda e: sys.exit(f"film.html: {e}"))
    pg.goto(f"http://127.0.0.1:{port}/film.html")
    pg.evaluate("window.ready")
    return b, pg


def part(job):
    port, a, z, out = job
    with sync_playwright() as p:
        b, pg = open_page(p, port)
        ff = subprocess.Popen(["ffmpeg", "-y", "-loglevel", "error", "-f", "image2pipe", "-c:v", "mjpeg", "-framerate", str(FPS), "-i", "-", "-vf", "format=yuv420p",
                               "-c:v", "libx264", "-crf", "20", "-preset", "medium", "-pix_fmt", "yuv420p", out + ".tmp.mp4"], stdin=subprocess.PIPE)
        for f in range(a * FPS, z * FPS):
            pg.evaluate("t=>window.seek(t)", f / FPS)
            ff.stdin.write(pg.screenshot(type="jpeg", quality=92))
        ff.stdin.close()
        if ff.wait():
            sys.exit("ffmpeg failed")
        b.close()
    os.replace(out + ".tmp.mp4", out)
    return out


def preview(video, out):
    """A silent, looping picture of the best moments with a play button, for the README."""
    w, h, fps = 960, 540, 12
    pick = "+".join(f"between(t,{a},{z})" for a, z in PREVIEW)
    raw = subprocess.run(["ffmpeg", "-loglevel", "error", "-i", video, "-an", "-vf", f"select='{pick}',setpts=N/{FPS}/TB,fps={fps},scale={w}:{h}:flags=lanczos",
                          "-f", "rawvideo", "-pix_fmt", "rgb24", "-"], stdout=subprocess.PIPE, check=True).stdout
    big = Image.new("RGBA", (w * 2, h * 2), (0, 0, 0, 0))
    d, x, y = ImageDraw.Draw(big), w, h
    d.ellipse((x - 92, y - 92, x + 92, y + 92), fill=(7, 14, 24, 190), outline=(255, 255, 255, 235), width=6)
    d.polygon([(x - 28, y - 44), (x - 28, y + 44), (x + 48, y)], fill=(255, 255, 255, 245))
    button = big.resize((w, h), Image.LANCZOS)
    frames = []
    for i in range(0, len(raw), w * h * 3):
        f = Image.frombytes("RGB", (w, h), raw[i:i + w * h * 3])
        f.paste(button, (0, 0), button)
        frames.append(f)
    frames[0].save(out, save_all=True, append_images=frames[1:], duration=round(1000 / fps), loop=0, quality=62, method=4)


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("assets"); ap.add_argument("--still", type=float, nargs="*"); ap.add_argument("--work", default="")
    args = ap.parse_args()
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Files, assets=args.assets))
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    port, work = srv.server_port, args.work or tempfile.mkdtemp()
    os.makedirs(work, exist_ok=True)
    if args.still:
        with sync_playwright() as p:
            b, pg = open_page(p, port)
            for t in args.still:
                pg.evaluate("t=>window.seek(t)", t)
                pg.screenshot(path=os.path.join(work, f"still-{t:05.2f}.jpg"), type="jpeg", quality=92)
            b.close()
        return print("stills in", work)
    jobs = [(port, a, z, os.path.join(work, f"part{i}.mp4")) for i, (a, z) in enumerate(zip(CUTS, CUTS[1:]))]
    with ProcessPoolExecutor(2) as pool:
        parts = list(pool.map(part, jobs))
    run = lambda *c: subprocess.run(c, check=True)
    ff = ["ffmpeg", "-y", "-loglevel", "error"]
    open(os.path.join(work, "list.txt"), "w").write("".join(f"file '{x}'\n" for x in parts))
    run(*ff, "-f", "concat", "-safe", "0", "-i", os.path.join(work, "list.txt"), "-c", "copy", os.path.join(work, "silent.mp4"))
    run(sys.executable, os.path.join(HERE, "music.py"), os.path.join(work, "music.wav"))
    # GitHub takes videos up to 10 MB, so the finished film is encoded once more, smaller.
    video = os.path.join(IMAGES, "valkyrie.mp4")
    run(*ff, "-i", os.path.join(work, "silent.mp4"), "-i", os.path.join(work, "music.wav"), "-map", "0:v", "-map", "1:a",
        "-c:v", "libx264", "-crf", "23", "-preset", "slow", "-tune", "animation", "-pix_fmt", "yuv420p",
        "-af", "volume=-3dB", "-c:a", "aac", "-b:a", "192k", "-shortest", "-movflags", "+faststart", video)
    preview(video, os.path.join(IMAGES, "valkyrie-preview.webp"))
    print("wrote docs/images/valkyrie.mp4 and valkyrie-preview.webp")


if __name__ == "__main__":
    main()

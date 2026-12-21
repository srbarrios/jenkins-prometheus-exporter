#!/usr/bin/env python3
"""Capture screenshots and a screen recording of the Grafana dashboards.

It drives a headless Chromium (Playwright) against the docker compose demo, so
the images in docs/ are generated, not hand-made, and can be refreshed after
any dashboard change:

    docker compose -f deploy/docker-compose.yml up --build -d   # wait ~15 min
    pip install playwright && playwright install chromium
    python3 hack/capture_media.py --grafana http://localhost:3000
    hack/make_gif.sh                                            # needs ffmpeg

Output: docs/img/home.png, docs/img/<type>-<section>.png (one image per
dashboard section) and docs/media/tour.webm.
"""
import argparse
import glob
import os
import shutil
import time

from playwright.sync_api import sync_playwright

HERE = os.path.dirname(__file__)
TYPES = ["unit", "integration", "e2e"]
# Row title -> short name used in file names (see hack/gen_dashboards.py).
SECTIONS = {
    "Health of the period": "summary",
    "Recovery: how fast do we get green again?": "recovery",
    "Flaky, failing and slow tests": "tests",
    "Pipeline stages: where does the time go?": "stages",
    "Versions and environments: where does it fail?": "versions",
}
RANGE = "from=now-15m&to=now"   # overridden by --range


def url(base, uid):
    return "%s/d/%s?orgId=1&%s&refresh=&kiosk" % (base.rstrip("/"), uid, RANGE)


def settle(page, seconds=7):
    page.wait_for_load_state("networkidle")
    time.sleep(seconds)  # let panels query Prometheus and draw


def section_boxes(page):
    """y position of every section title and the bottom of the last panel."""
    boxes = []
    for title, name in SECTIONS.items():
        loc = page.get_by_text(title, exact=True)
        if loc.count():
            boxes.append((loc.first.bounding_box()["y"], name))
    boxes.sort()
    bottom = max((e.bounding_box()["y"] + e.bounding_box()["height"]
                  for e in page.locator(".react-grid-item").all() if e.bounding_box()), default=0)
    return boxes, bottom


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--grafana", default="http://localhost:3000")
    ap.add_argument("--out", default=os.path.join(HERE, "..", "docs", "img"))
    ap.add_argument("--video-dir", default=os.path.join(HERE, "..", "docs", "media"))
    ap.add_argument("--width", type=int, default=1600)
    ap.add_argument("--range", default="15m", help="time range of the dashboards, for example 15m or 4h (use a long one after a long run)")
    args = ap.parse_args()
    os.makedirs(args.out, exist_ok=True)
    os.makedirs(args.video_dir, exist_ok=True)
    tmp_video = os.path.join(args.video_dir, ".tmp")
    shutil.rmtree(tmp_video, ignore_errors=True)
    W = args.width
    global RANGE
    RANGE = "from=now-%s&to=now" % args.range

    with sync_playwright() as p:
        browser = p.chromium.launch()

        # 1) Screenshots. A very tall viewport shows every panel at once
        #    (Grafana scrolls inside its own container); each section is then
        #    cropped by the position of its row title.
        ctx = browser.new_context(viewport={"width": W, "height": 2300})
        page = ctx.new_page()
        page.goto(url(args.grafana, "testops-home"))
        settle(page)
        path = os.path.join(args.out, "home.png")
        page.screenshot(path=path)
        print("wrote", os.path.normpath(path))
        ctx.close()

        for t in TYPES:
            ctx = browser.new_context(viewport={"width": W, "height": 7000})
            page = ctx.new_page()
            page.goto(url(args.grafana, "testops-%s" % t))
            settle(page, 10)
            boxes, bottom = section_boxes(page)
            for i, (y, name) in enumerate(boxes):
                end = boxes[i + 1][0] - 6 if i + 1 < len(boxes) else bottom + 8
                start = 0 if i == 0 else y - 6  # the first crop keeps the variable bar
                path = os.path.join(args.out, "%s-%s.png" % (t, name))
                if end <= start + 40:   # section without panels on this dashboard
                    print("skipped", name, "for", t)
                    continue
                try:
                    page.screenshot(path=path, clip={"x": 0, "y": start, "width": W, "height": end - start})
                except Exception as exc:  # a section outside the page
                    print("skipped", name, "for", t, "-", str(exc).splitlines()[0])
                    continue
                print("wrote", os.path.normpath(path))
            ctx.close()

        # 2) A guided tour as a video: home, then each type with a slow scroll.
        ctx = browser.new_context(viewport={"width": W, "height": 900},
                                  record_video_dir=tmp_video, record_video_size={"width": W, "height": 900})
        page = ctx.new_page()
        page.goto(url(args.grafana, "testops-home"))
        settle(page, 6)
        time.sleep(3)
        for t, steps in (("unit", 4), ("integration", 5), ("e2e", 6)):
            page.goto(url(args.grafana, "testops-%s" % t))
            settle(page, 6)
            time.sleep(1.5)
            for _ in range(steps):
                page.mouse.move(W // 2, 500)
                page.mouse.wheel(0, 650)
                time.sleep(1.6)
        ctx.close()  # flushes the video
        browser.close()

    vids = glob.glob(os.path.join(tmp_video, "*.webm"))
    if vids:
        dest = os.path.join(args.video_dir, "tour.webm")
        shutil.move(vids[0], dest)
        print("wrote", os.path.normpath(dest))
    shutil.rmtree(tmp_video, ignore_errors=True)


if __name__ == "__main__":
    main()

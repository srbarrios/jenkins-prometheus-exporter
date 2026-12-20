#!/usr/bin/env bash
# Convert docs/media/tour.webm (recorded by hack/capture_media.py) into
#   docs/media/tour.mp4  - full quality, for the "watch the video" link
#   docs/media/tour.gif  - small, sped-up, shown inline in the README
# Requires ffmpeg.
set -euo pipefail
cd "$(dirname "$0")/../docs/media"

ffmpeg -y -loglevel error -i tour.webm -c:v libx264 -pix_fmt yuv420p -crf 26 -movflags +faststart tour.mp4

# Two-pass palette keeps the GIF crisp with few colours.
ffmpeg -y -loglevel error -i tour.webm \
  -vf "setpts=PTS/2,fps=6,scale=900:-1:flags=lanczos,palettegen=max_colors=96:stats_mode=diff" /tmp/tour-palette.png
ffmpeg -y -loglevel error -i tour.webm -i /tmp/tour-palette.png \
  -lavfi "setpts=PTS/2,fps=6,scale=900:-1:flags=lanczos [x]; [x][1:v] paletteuse=dither=bayer:bayer_scale=4" tour.gif

ls -lh tour.mp4 tour.gif

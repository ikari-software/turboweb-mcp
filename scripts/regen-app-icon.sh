#!/usr/bin/env bash
# Regenerate the app-icon sizes shipped in the extension, for both themes,
# from the design sources. Run after editing design/icons/app-icon.png (dark
# toolbars) or design/icons/app-icon-light.png (light toolbars, and the
# default: store listing, extensions page).
#
# Usage: scripts/regen-app-icon.sh
set -euo pipefail

cd "$(dirname "$0")/.."

SRC="design/icons/app-icon.png"
DST="extension/icons"

if [[ ! -f "$SRC" ]]; then
  echo "missing source: $SRC" >&2
  exit 1
fi

mkdir -p "$DST"
for size in 16 32 48 128; do
  magick "$SRC" -filter Lanczos -resize "${size}x${size}" -background none -strip \
    "${DST}/app-icon-${size}.png"
  echo "wrote ${DST}/app-icon-${size}.png"
done

# The light master has a wide margin and faint stray pixels: crop to the art,
# drop the near-transparent noise, and leave the store's margin only at 128.
LIGHT="design/icons/app-icon-light.png"
[[ -f "$LIGHT" ]] || { echo "missing source: $LIGHT" >&2; exit 1; }
box="$(magick "$LIGHT" -alpha extract -threshold 25% -format '%@' info:)"
for pair in 16:16 32:31 48:46 128:104; do
  size="${pair%%:*}"; art="${pair##*:}"
  magick "$LIGHT" -channel A -level 8%,100% +channel -crop "$box" +repage \
    -filter Lanczos -resize "${art}x${art}" -background none -gravity center \
    -extent "${size}x${size}" -strip "${DST}/app-icon-light-${size}.png"
  echo "wrote ${DST}/app-icon-light-${size}.png"
done

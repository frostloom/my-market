#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "usage: $0 <rendered-manifest.yaml>" >&2
  exit 64
fi
manifest="$1"
if [ ! -s "$manifest" ]; then
  echo "rendered manifest is missing or empty: $manifest" >&2
  exit 65
fi

images="$(sed -n -e 's/^[[:space:]]*-[[:space:]]*image:[[:space:]]*//p' -e 's/^[[:space:]]*image:[[:space:]]*//p' "$manifest" | tr -d "\"'")"
if [ -z "$images" ]; then
  echo "rendered manifest contains no image references: $manifest" >&2
  exit 66
fi

fail=0
while IFS= read -r image; do
  case "$image" in
    *@sha256:*) ;;
    *)
      echo "mutable image reference: $image" >&2
      fail=1
      ;;
  esac
done <<< "$images"

if [ "$fail" -ne 0 ]; then
  echo "refusing production manifest: pin every image with @sha256:" >&2
  exit 1
fi
echo "all image references are digest-pinned"

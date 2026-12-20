#!/bin/bash
set -euo pipefail

if [[ $(uname -s) != Darwin ]]; then
  echo "Xuan.app requires macOS and Xcode Command Line Tools." >&2
  exit 1
fi

cd "$(dirname "$0")"
root="$(cd ../.. && pwd)"
# xuand writes web model credentials through Security.framework.
CGO_ENABLED=1 make -C "$root" build
swift build -c release --product Xuan
bin="$(swift build -c release --show-bin-path)"

app="$PWD/.build/Xuan.app"
mkdir -p "$app/Contents/MacOS"
install -m 644 Info.plist "$app/Contents/Info.plist"
install -m 755 "$bin/Xuan" "$app/Contents/MacOS/Xuan"
install -m 755 "$root/bin/xuand" "$app/Contents/MacOS/xuand"

# Local use only. Sign nested code first, then seal the bundle.
codesign --force --sign - "$app/Contents/MacOS/xuand"
codesign --force --sign - "$app"
codesign --verify --deep --strict "$app"
printf 'Built %s\n' "$app"

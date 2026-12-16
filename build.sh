#!/bin/bash
# Build Mwhats.app. Usage: ./build.sh [destination.app]
# Needs Go (brew install go) for the WhatsApp helper and the Xcode command line tools.
set -euo pipefail
cd "$(dirname "$0")"
APP="${1:-/Applications/Mwhats.app}"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources" build

# The WhatsApp helper.
(cd backend && go build -trimpath -ldflags "-s -w" -o ../build/mwhatsd .)
cp build/mwhatsd "$APP/Contents/MacOS/mwhatsd"

# App icon, drawn by a small script.
if [ ! -s build/AppIcon.icns ]; then
    swiftc -O tools/icon.swift -o build/icon-gen && build/icon-gen build/AppIcon.iconset \
        && iconutil -c icns build/AppIcon.iconset -o build/AppIcon.icns || echo "warning: icon not built"
fi
[ -s build/AppIcon.icns ] && cp build/AppIcon.icns "$APP/Contents/Resources/AppIcon.icns"

swiftc -O -swift-version 5 -parse-as-library \
    -target "$(uname -m)-apple-macosx14.0" \
    Sources/*.swift -o "$APP/Contents/MacOS/Mwhats"
cp Info.plist "$APP/Contents/Info.plist"

codesign --force --sign - "$APP/Contents/MacOS/mwhatsd"
codesign --force --sign - "$APP"
echo "Built $APP"

#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

: "${KIOSK_KEYSTORE_BASE64:?KIOSK_KEYSTORE_BASE64 is required}"
: "${KIOSK_KEYSTORE_PASSWORD:?KIOSK_KEYSTORE_PASSWORD is required}"
: "${KIOSK_KEY_ALIAS:?KIOSK_KEY_ALIAS is required}"
: "${KIOSK_KEY_PASSWORD:?KIOSK_KEY_PASSWORD is required}"

keystore=$(mktemp)
trap 'rm -f "$keystore"' EXIT
chmod 600 "$keystore"
printf '%s' "$KIOSK_KEYSTORE_BASE64" | base64 -d > "$keystore"

version=$(node -p "require('./app.json').expo.version")
code=$(git rev-list --count HEAD)

CI=1 CLOCKWISE_KIOSK_VERSION_CODE="$code" npx expo prebuild --platform android --clean --no-install

cd android
ORG_GRADLE_PROJECT_clockwiseKioskStoreFile="$keystore" \
ORG_GRADLE_PROJECT_clockwiseKioskStorePassword="$KIOSK_KEYSTORE_PASSWORD" \
ORG_GRADLE_PROJECT_clockwiseKioskKeyAlias="$KIOSK_KEY_ALIAS" \
ORG_GRADLE_PROJECT_clockwiseKioskKeyPassword="$KIOSK_KEY_PASSWORD" \
./gradlew assembleRelease -PreactNativeArchitectures=arm64-v8a,x86_64
cd ..

out=$(git rev-parse --show-toplevel)/dist/apps/kiosk
mkdir -p "$out"
cp android/app/build/outputs/apk/release/app-release.apk "$out/clockwise-kiosk-${version}-${code}.apk"
echo "$out/clockwise-kiosk-${version}-${code}.apk"

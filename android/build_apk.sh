#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
SDK="${ANDROID_HOME:-/opt/android-sdk}"
BUILD_TOOLS="${ANDROID_BUILD_TOOLS:-$SDK/build-tools/35.0.0}"
ANDROID_JAR="${ANDROID_PLATFORM_JAR:-$SDK/platforms/android-35/android.jar}"

APP_DIR="$ROOT_DIR/android/app/src/main"
OUT_DIR="$ROOT_DIR/android/build"
DIST_DIR="$ROOT_DIR/dist"
KEYSTORE="${KEYSTORE_PATH:-$DIST_DIR/plainote-release.jks}"
KEY_ALIAS="${KEY_ALIAS:-plainote}"
KEY_PASS="${KEY_PASS:-plainote2026release}"
APK_NAME="${APK_NAME:-Plainote-android-v0.7.1.apk}"

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR/res_compiled" "$OUT_DIR/gen" "$OUT_DIR/classes" "$OUT_DIR/dex" "$OUT_DIR/apk_stage/lib" "$DIST_DIR"

if [ ! -f "$KEYSTORE" ]; then
  keytool -genkeypair -v \
    -keystore "$KEYSTORE" \
    -storetype PKCS12 \
    -alias "$KEY_ALIAS" \
    -keyalg RSA -keysize 2048 -validity 10000 \
    -storepass "$KEY_PASS" -keypass "$KEY_PASS" \
    -dname "CN=Plainote, OU=Personal, O=Plainote, L=Local, ST=Local, C=CN"
fi

"$BUILD_TOOLS/aapt2" compile --dir "$APP_DIR/res" -o "$OUT_DIR/res.zip"
"$BUILD_TOOLS/aapt2" link \
  -I "$ANDROID_JAR" \
  --manifest "$APP_DIR/AndroidManifest.xml" \
  --java "$OUT_DIR/gen" \
  --min-sdk-version 26 \
  --target-sdk-version 35 \
  -o "$OUT_DIR/unsigned.apk" \
  "$OUT_DIR/res.zip"

javac --release 11 \
  -classpath "$ANDROID_JAR" \
  -d "$OUT_DIR/classes" \
  "$OUT_DIR/gen/com/plainote/app/R.java" \
  "$APP_DIR/java/com/plainote/app/ApkFileProvider.java" \
  "$APP_DIR/java/com/plainote/app/MainActivity.java"

"$BUILD_TOOLS/d8" \
  --min-api 26 \
  --lib "$ANDROID_JAR" \
  --output "$OUT_DIR/dex" \
  $(find "$OUT_DIR/classes" -name "*.class")

cp "$OUT_DIR/dex/classes.dex" "$OUT_DIR/apk_stage/classes.dex"
cp -r "$APP_DIR/jniLibs/." "$OUT_DIR/apk_stage/lib/"
(cd "$OUT_DIR/apk_stage" && zip -q -r "$OUT_DIR/unsigned.apk" classes.dex lib)

"$BUILD_TOOLS/zipalign" -f -p 4 "$OUT_DIR/unsigned.apk" "$OUT_DIR/aligned.apk"
"$BUILD_TOOLS/apksigner" sign \
  --ks "$KEYSTORE" \
  --ks-key-alias "$KEY_ALIAS" \
  --ks-pass "pass:$KEY_PASS" \
  --key-pass "pass:$KEY_PASS" \
  --out "$DIST_DIR/$APK_NAME" \
  "$OUT_DIR/aligned.apk"

"$BUILD_TOOLS/apksigner" verify --print-certs "$DIST_DIR/$APK_NAME"
ls -lh "$DIST_DIR/$APK_NAME" "$KEYSTORE"

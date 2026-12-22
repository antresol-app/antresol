#!/bin/sh
# Fetches the pinned ONNX Runtime (CPU, MIT) of the audio helper from its
# official release, checks it and puts the library in <dir>/lib and its
# licence and notices in <dir>/doc.
#
#   scripts/onnxruntime.sh linux-amd64|linux-arm64|darwin-arm64 <dir>
#
# A new version: VERSION and the three checksums below, then
# third_party/audioml/onnxruntime.LICENSE and scripts/third-party-licenses.sh.
set -eu
VERSION=1.32.0
usage() { echo "usage: onnxruntime.sh linux-amd64|linux-arm64|darwin-arm64 <dir>" >&2; exit 2; }
[ $# -eq 2 ] || usage
case $1 in
linux-amd64) name=linux-x64 sum=bb169b7e374731730d2ae406fb39de7be4b315f413a9132efe896261c31bb503 lib=libonnxruntime.so.$VERSION as=libonnxruntime.so.1 ;;
linux-arm64) name=linux-aarch64 sum=81a46251dd90da4122f4b9ceb4433f836fbc79ee1eddffca7c09033af81a1939 lib=libonnxruntime.so.$VERSION as=libonnxruntime.so.1 ;;
darwin-arm64) name=osx-arm64 sum=8ddca23f532b9d4fbb279ba9b08dab6c0ac94fdc9aec2eb44a1db7049216c043 lib=libonnxruntime.$VERSION.dylib as=libonnxruntime.dylib ;;
*) usage ;;
esac
dir=onnxruntime-$name-$VERSION
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/ort.tgz" "https://github.com/microsoft/onnxruntime/releases/download/v$VERSION/$dir.tgz"
if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/ort.tgz"); else got=$(shasum -a 256 "$tmp/ort.tgz"); fi
[ "${got%% *}" = "$sum" ] || { echo "onnxruntime.sh: $dir.tgz: checksum ${got%% *}, want $sum" >&2; exit 1; }
tar -xzf "$tmp/ort.tgz" -C "$tmp"
# the archive's own names may start with ./
mkdir -p "$2/lib" "$2/doc"
cp "$tmp"/$dir/lib/$lib "$2/lib/$as"
cp "$tmp"/$dir/LICENSE "$tmp"/$dir/ThirdPartyNotices.txt "$2/doc/"

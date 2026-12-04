#!/bin/sh
# Builds the programs for a release into dist/
# Usage: deploy/build-release.sh v1.2.3
set -eu

version=${1:?usage: deploy/build-release.sh version}

case $version in
*[!A-Za-z0-9.+-]*)
	echo "invalid version: $version" >&2
	exit 1
	;;
esac

cd "$(dirname "$0")/.."

mkdir -p dist
if [ -n "$(ls -A dist)" ]; then
	echo "dist is not empty, delete its contents first" >&2
	exit 1
fi

for platform in linux/amd64 linux/arm64 linux/arm windows/amd64 windows/arm64 darwin/amd64 darwin/arm64; do
	os=${platform%/*}
	arch=${platform#*/}
	file=cloudflare-ddns_${os}_$arch

	if [ "$os" = windows ]; then
		file=$file.exe
	fi

	echo "building $file"

	# GOARM=6 also runs on the first Raspberry Pi models.
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOARM=6 \
		go build -trimpath -ldflags "-s -w -X main.version=$version" -o "dist/$file" .
done

cd dist
sha256sum cloudflare-ddns_* >SHA256SUMS

#!/usr/bin/env bash
# Sets the browser that Phishing Club downloads to the current stable Chrome
# for Testing build. Run it when a release is prepared, then run the tests.
#
# It reads the version from Google, downloads the Linux builds, and writes the
# version, sizes and SHA-256 checksums into remotebrowser/browserdownload.go.
set -euo pipefail

cd "$(dirname "$0")/.."
target=remotebrowser/browserdownload.go
host=https://storage.googleapis.com/chrome-for-testing-public
versions=https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions.json

version=${1:-$(curl -fsS "$versions" | sed -n 's/.*"Stable":{[^}]*"version":"\([0-9.]*\)".*/\1/p')}
if ! [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
	echo "could not read the stable version, got '$version'" >&2
	exit 1
fi
echo "version $version"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# download and hash both builds first, so nothing is written when one fails
declare -A sums sizes
for platform in linux64 linux-arm64; do
	file="$tmp/chrome-$platform.zip"
	curl -fsS -o "$file" "$host/$version/$platform/chrome-$platform.zip"
	sums[$platform]=$(sha256sum "$file" | cut -d' ' -f1)
	sizes[$platform]=$(stat -c %s "$file")
	echo "$platform ${sizes[$platform]} ${sums[$platform]}"
done

sed -i -E "s|^(const pinnedBrowserVersion = \").*(\")$|\1$version\2|" "$target"
for pair in amd64:linux64 arm64:linux-arm64; do
	arch=${pair%%:*}
	platform=${pair##*:}
	sed -i -E "s|^(\t\"$arch\": \{platform: \"$platform\", sha256: \")[0-9a-f]*(\", size: )[0-9]*(\},)$|\1${sums[$platform]}\2${sizes[$platform]}\3|" "$target"
done

# every value must be in the file now, or its format changed and sed missed it
grep -q "^const pinnedBrowserVersion = \"$version\"$" "$target" || { echo "the version was not written" >&2; exit 1; }
for platform in linux64 linux-arm64; do
	grep -q "platform: \"$platform\", sha256: \"${sums[$platform]}\", size: ${sizes[$platform]}}" "$target" ||
		{ echo "the checksum of $platform was not written" >&2; exit 1; }
done
echo "wrote $target, now run the remotebrowser tests with a real browser"

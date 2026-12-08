#!/bin/sh
set -e

# build a single, self contained binary with the frontend embedded
# uses docker only, no host go or node toolchain is needed
# output is build/phishingclub at the repo root
#
# this mirrors .github/workflows/release.yml: same pinned images, same
# musl static cgo build. pinning the images is what keeps the frontend
# build reproducible, a floating node tag pulls a newer node that can
# run out of heap on the production bundle.
#
# defaults to linux amd64, override the arch with:
#   BIN_ARCH=arm64 ./backend/build_scripts/build.sh   (needs qemu locally)
# override the version string (defaults to git describe) with:
#   VERSION=1.2.3 ./backend/build_scripts/build.sh

# pinned images, keep in sync with .github/workflows/release.yml
NODE_IMAGE="node@sha256:968df39aedcea65eeb078fb336ed7191baf48f972b4479711397108be0966920" # node:22-alpine
GO_IMAGE_AMD64="golang@sha256:bff16a94c0b4b6d9642581e2a3aa81beb3edb940b2f5a3aac1d22c6a68cb7747" # golang:1.27.3-alpine linux/amd64
GO_IMAGE_ARM64="golang@sha256:ee0dcdc452cb73890363fbef65fc333aeb0da7c24ba52f2c6428a37b0e7f4f1c" # golang:1.27.3-alpine linux/arm64

# resolve the repo root from this script location so it works from any cwd
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/../.." && pwd)
cd "$REPO_ROOT"

USER_ID=$(id -u)
GROUP_ID=$(id -g)
HASH=$(git rev-parse --short HEAD)
VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
BIN_ARCH=${BIN_ARCH:-amd64}

case "$BIN_ARCH" in
	amd64) GO_IMAGE="$GO_IMAGE_AMD64"; PLATFORM="" ;;
	arm64) GO_IMAGE="$GO_IMAGE_ARM64"; PLATFORM="--platform linux/arm64" ;;
	*) echo "unsupported BIN_ARCH=$BIN_ARCH (use amd64 or arm64)"; exit 1 ;;
esac

echo "### Building frontend"
# remove any old builds so nothing stale gets embedded
# the portal folder keeps its tracked .gitkeep, only its contents go
rm -rf frontend/build frontend/build-portal backend/frontend/build
mkdir -p backend/frontend/portal_build
find backend/frontend/portal_build -mindepth 1 ! -name .gitkeep -exec rm -rf {} +

# NODE_OPTIONS only raises the heap ceiling, it does not change the output
# bundle. the production build can peak above node's 2gb default on machines
# with many cores (more parallel transforms in flight), where the small CI
# runner stays under it.
sudo docker run --rm \
	-e NODE_OPTIONS=--max-old-space-size=4096 \
	-v "$REPO_ROOT/frontend":/app \
	-w /app \
	"$NODE_IMAGE" \
	sh -c "npm ci && npm run build-production && npm run build-portal-production"

# place the compiled frontend where the go binary embeds it
# (backend/frontend/frontend.go does //go:embed build/*)
mkdir -p backend/frontend/build
cp -r frontend/build/* backend/frontend/build/

# the portal app, embedded by backend/frontend/portal.go. its build script
# already failed above if the bundle holds an admin API path. without an
# index.html the binary would serve no portal, so stop here instead
cp -r frontend/build-portal/* backend/frontend/portal_build/
test -f backend/frontend/portal_build/index.html

echo "### Building binary for linux/$BIN_ARCH (version $VERSION, hash ph$HASH)"
mkdir -p build

# cgo build statically linked against musl, matches the release binary
sudo docker run --rm $PLATFORM \
	-v "$REPO_ROOT":/app \
	-w /app/backend \
	"$GO_IMAGE" \
	sh -c "apk add --no-cache gcc musl-dev && go build -trimpath \
		-ldflags='-X github.com/phishingclub/phishingclub/version.hash=ph$HASH -X github.com/phishingclub/phishingclub/version.version=$VERSION -linkmode=external -extldflags=-static' \
		-tags production -o /app/build/phishingclub main.go"

# the containers run as root, hand the build outputs back to the caller
sudo chown -R "$USER_ID:$GROUP_ID" build frontend/build frontend/build-portal frontend/.svelte-kit-portal frontend/node_modules backend/frontend/build backend/frontend/portal_build

echo "### Done"
ls -lh "$REPO_ROOT/build/phishingclub"

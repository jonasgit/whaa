#!/bin/sh
# Builds hemaktie for every supported platform into dist/.
#   ./make.sh          build all targets
#   ./make.sh test     run the tests natively
#   ./make.sh clean    delete dist/
# The 32-bit Windows build reads HEMAKTIE.MDB through ODBC; all others read
# HEMAKTIE.sqlite. No cgo is needed for any target.
set -e
cd "$(dirname "$0")"

build() { # GOOS GOARCH output
	GOOS=$1 GOARCH=$2 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "dist/$3" .
	echo "built dist/$3"
}

case "${1:-build}" in
build)
	build windows 386   hemaktie-win32.exe
	build windows amd64 hemaktie-win64.exe
	build windows arm64 hemaktie-winarm64.exe
	build linux   amd64 hemaktie-linux-amd64
	build linux   arm64 hemaktie-linux-arm64
	build darwin  amd64 hemaktie-macos-amd64
	build darwin  arm64 hemaktie-macos-arm64
	;;
test)
	go test ./...
	;;
clean)
	rm -rf dist
	;;
*)
	echo "usage: ./make.sh [build|test|clean]" >&2
	exit 2
	;;
esac

#!/bin/bash
# Build the Ahoy compiler

echo "Building Ahoy compiler..."

# Build at Go's default GOAMD64=v1 baseline so the result runs on any x86-64
# CPU (and on arm64 and other architectures as usual). If you only ever run
# the compiler on this machine you can opt into GOAMD64=v3 (AVX2) yourself:
#   GOAMD64=v3 ./build.sh
# It measured ~2% faster on the Bell editor build, but the binary then needs
# AVX2, so it is not the default.
if ! (cd source && go build -o ../ahoy-bin . && cp ../ahoy-bin ../test/ahoy-bin); then
    echo "✗ Build failed"
    exit 1
fi

echo "✓ Built ahoy-bin successfully (also copied to test/ahoy-bin)"
echo ""
echo "Usage:"
echo "  ./ahoy-bin -f test/input/test.ahoy -r"
echo ""
echo "Or from source directory:"
echo "  cd source && go run . -f ../test/input/test.ahoy -r"

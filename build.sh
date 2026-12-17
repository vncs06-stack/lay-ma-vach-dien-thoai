#!/bin/sh
# Dựng bản web: biên dịch phần Go sang WebAssembly và chép vào site/.
set -e
cd "$(dirname "$0")"
(cd go && GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o ../site/mv.wasm .)
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" site/wasm_exec.js
V=$(date +%Y%m%d%H%M%S)
sed -i "s/const VER = 'mv-[^']*'/const VER = 'mv-$V'/" site/sw.js
echo "built $V"

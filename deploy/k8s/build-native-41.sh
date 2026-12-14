#!/usr/bin/env bash
# 41 上的原生编译（不走 golang/node 基础镜像，镜像站拉大镜像太慢）：
#   1. go 编译三个二进制
#   2. npm ci + vite release 构建前端 dist
# 产物统一放 /home/test/out，供后面的镜像组装使用。
set -euo pipefail

SRC=/home/test/ai-devops
OUT=/home/test/out

rm -rf "$OUT"
mkdir -p "$OUT/bin"

echo "===== 1. Go 编译 ====="
export GOPROXY=https://goproxy.cn,direct
export GOFLAGS=-mod=mod
export CGO_ENABLED=0
export GOOS=linux
cd "$SRC/backend"
go build -trimpath -ldflags="-s -w" -o "$OUT/bin/server" ./cmd/server
go build -trimpath -ldflags="-s -w" -o "$OUT/bin/seed-admin" ./cmd/seed-admin
go build -trimpath -ldflags="-s -w" -o "$OUT/bin/migrate-sqlite-to-mysql" ./cmd/migrate-sqlite-to-mysql
ls -lh "$OUT/bin"

echo "===== 2. 前端构建 ====="
cd "$SRC/frontend"
npm ci --no-audit --no-fund --registry=https://registry.npmjs.org
npx vue-tsc --noEmit
npx vite build --mode release
cp -r dist "$OUT/dist"
du -sh "$OUT/dist"
ls "$OUT/dist"

echo "===== 3. 组装上下文 ====="
mkdir -p "$OUT/ctx/bin" "$OUT/ctx/dist"
cp "$OUT/bin/"* "$OUT/ctx/bin/"
cp -r "$OUT/dist/." "$OUT/ctx/dist/"
cp "$SRC/deploy/k8s/nginx.conf" "$OUT/ctx/nginx.conf"
ls -R "$OUT/ctx" | head -20
echo "DONE"

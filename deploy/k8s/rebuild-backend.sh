#!/usr/bin/env bash
# 只重建后端镜像（前端没改时用这个，省一次 npm ci + vite build）。
#
# 前提：/home/test/out/ctx 已存在（由 build-native-41.sh 首次生成），
# 里面保留 bin/ 与 nginx.conf；本脚本只替换 bin/ 里的 Go 二进制。
set -euo pipefail

SRC=/home/test/ai-devops/backend
CTX=/home/test/out/ctx
REG=ctmc-nexus-01:5000
TAG=${1:-v1}

cd "$SRC"
export GOPROXY=https://goproxy.cn,direct
export CGO_ENABLED=0
export GOOS=linux

echo "===== build ====="
go build -trimpath -ldflags="-s -w" -o /tmp/server ./cmd/server
go build -trimpath -ldflags="-s -w" -o /tmp/seed-admin ./cmd/seed-admin

echo "===== stage ====="
# 产物目录历史上被 root 持有（镜像组装用 sudo），拷贝必须走 sudo。
sudo bash -c "mkdir -p $CTX/bin && cp /tmp/server /tmp/seed-admin $CTX/bin/ && chmod +x $CTX/bin/*"
ls -lh "$CTX/bin"

echo "===== image ====="
cd "$CTX"
sudo docker build --network host -f /home/test/Dockerfile.backend.prebuilt \
  -t "$REG/ops-platform/ai-devops-backend:$TAG" . 2>&1 | tail -6

echo "===== push ====="
sudo docker push "$REG/ops-platform/ai-devops-backend:$TAG" 2>&1 | tail -3

echo BE_DONE

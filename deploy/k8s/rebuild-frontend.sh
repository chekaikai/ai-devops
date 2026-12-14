#!/usr/bin/env bash
# 只重建前端镜像（Go 二进制没改时用这个，省一次 go build + npm ci 的时间）。
#
# 注意 dist 与 out/ctx 历史上被 root 持有（镜像组装用 sudo），
# 所以清空/拷贝必须走 sudo，否则 vite 会 EACCES 清不掉旧产物。
set -euo pipefail

SRC=/home/test/ai-devops/frontend
CTX=/home/test/out/ctx
REG=ctmc-nexus-01:5000
TAG=${1:-v1}

cd "$SRC"
sudo bash -c "rm -rf $SRC/dist $CTX/dist"

echo "===== typecheck ====="
npx vue-tsc --noEmit

echo "===== build ====="
npx vite build --mode release 2>&1 | tail -6

echo "===== stage ====="
sudo bash -c "mkdir -p $CTX && cp -r $SRC/dist $CTX/dist"

echo "===== image ====="
cd "$CTX"
sudo docker build --network host -f /home/test/Dockerfile.frontend.prebuilt \
  -t "$REG/ops-platform/ai-devops-frontend:$TAG" . 2>&1 | tail -6

echo "===== push ====="
sudo docker push "$REG/ops-platform/ai-devops-frontend:$TAG" 2>&1 | tail -3

echo FE_DONE

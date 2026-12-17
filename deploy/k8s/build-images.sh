#!/usr/bin/env bash
# 在 41（有外网）构建前后端两个镜像并推送到 45 的 nexus。
# 用法：sudo bash /home/test/build-images.sh [tag]
set -euo pipefail

TAG="${1:-v1}"
REG="ctmc-nexus-01:5000"
NS="ops-platform"
SRC="/home/test/ai-devops"
MIRROR="docker.m.daocloud.io/library"

cd "$SRC"

echo "===== 0. 登录 nexus ====="
printf '%s' "${REGISTRY_PASSWORD:?需要设置 REGISTRY_PASSWORD}" | docker login "$REG" --username "${REGISTRY_USER:?需要设置 REGISTRY_USER}" --password-stdin

echo "===== 1. 构建后端镜像 ====="
docker build --network host \
  -f deploy/k8s/Dockerfile.backend \
  --build-arg GO_IMAGE="${MIRROR}/golang:1.23-alpine" \
  --build-arg RUNTIME_IMAGE="${MIRROR}/alpine:3.20" \
  --build-arg GOPROXY=https://goproxy.cn,direct \
  -t "${REG}/${NS}/ai-devops-backend:${TAG}" \
  . 2>&1 | tail -40

echo "===== 2. 构建前端镜像 ====="
docker build --network host \
  -f deploy/k8s/Dockerfile.frontend \
  --build-arg NODE_IMAGE="${MIRROR}/node:20-alpine" \
  --build-arg NGINX_IMAGE="${MIRROR}/nginx:1.27-alpine" \
  --build-arg NPM_REGISTRY=https://registry.npmjs.org \
  -t "${REG}/${NS}/ai-devops-frontend:${TAG}" \
  . 2>&1 | tail -40

echo "===== 3. 推送镜像 ====="
docker push "${REG}/${NS}/ai-devops-backend:${TAG}"
docker push "${REG}/${NS}/ai-devops-frontend:${TAG}"

echo "===== 4. 结果 ====="
docker images | grep ai-devops || true

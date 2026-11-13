# 单镜像交付：前端静态资源 + Go API 在同一个容器里，Go 直接托管 dist/。
# 因此不需要 Nginx，也没有跨容器反代的一跳。
#
# 构建上下文是「devops-backend 的父目录」，因为要同时拿到前后端两个目录：
#   docker compose -f devops-backend/compose.yaml up --build
# 或在 devops-backend 目录下直接 docker compose up --build。

# ── 1. 前端构建 ────────────────────────────────────────────────
FROM node:20-alpine AS web
WORKDIR /web

# 先只拷依赖清单：源码变化时可以命中 npm ci 的层缓存。
COPY devops-frontend/package.json devops-frontend/package-lock.json ./
RUN npm ci

COPY devops-frontend/ ./
RUN npm run build

# ── 2. Go 构建 ────────────────────────────────────────────────
FROM golang:1.23-alpine AS api
WORKDIR /src

COPY devops-backend/go.mod devops-backend/go.sum ./
RUN go mod download

COPY devops-backend/ ./
# 静态编译：运行时镜像不需要 libc，modernc sqlite 也是纯 Go。
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
      -o /out/migrate-sqlite-to-mysql ./cmd/migrate-sqlite-to-mysql \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
      -o /out/seed-admin ./cmd/seed-admin

# ── 3. 运行时 ─────────────────────────────────────────────────
FROM alpine:3.20

# git：发布表单的分支下拉（git ls-remote）与虚拟机部署的本机构建都依赖它。
RUN apk add --no-cache ca-certificates tzdata git openssh-client \
 && addgroup -S app && adduser -S -G app -h /app app

WORKDIR /app
COPY --from=api /out/server /app/server
COPY --from=api /out/migrate-sqlite-to-mysql /app/migrate-sqlite-to-mysql
COPY --from=api /out/seed-admin /app/seed-admin
COPY --from=web /web/dist /app/dist

# 制品目录独立于镜像层：容器重建不丢已上传的 jar/war。
RUN mkdir -p /data/artifacts && chown -R app:app /app /data

USER app
ENV APP_ENV=production \
    API_PORT=8081 \
    ARTIFACT_DIR=/data/artifacts

EXPOSE 8081
VOLUME ["/data/artifacts"]

# /ready 会真正查一次数据库；数据库没起来时容器保持 unhealthy。
HEALTHCHECK --interval=30s --timeout=3s --start-period=30s --retries=3 \
  CMD wget -qO- "http://127.0.0.1:${API_PORT}/ready" >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/server"]

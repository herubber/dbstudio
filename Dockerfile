# ==============================================================================
# DBStudio 多阶段离线生产镜像（零 CGO 静态单二进制 + 非 root 最小运行层）
# ==============================================================================

# 阶段 1：构建全离线 React 19 前端静态产物
FROM oven/bun:1-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml* web/bun.lock* ./
RUN bun install --frozen-lockfile || bun install
COPY web/ ./
RUN bun run build

# 阶段 2：编译内嵌前端的零 CGO 静态 Go 单二进制
FROM golang:alpine AS go-builder
ENV GOTOOLCHAIN=auto
ARG VERSION=0.1.0
ARG COMMIT=docker
ARG BUILD_TIME=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=web-builder /src/web/dist ./internal/webembed/dist
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/herubber/dbstudio/internal/core.Version=${VERSION} -X github.com/herubber/dbstudio/internal/core.Commit=${COMMIT} -X github.com/herubber/dbstudio/internal/core.BuildTime=${BUILD_TIME}" \
    -o /out/dbstudio ./cmd/dbstudio

# 阶段 3：最小生产运行时（~45MB，非 root 运行，含时区与基础证书）
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S dbstudio \
    && adduser -S -G dbstudio -h /app dbstudio \
    && mkdir -p /data /app/uploads \
    && chown -R dbstudio:dbstudio /data /app

WORKDIR /app
COPY --from=go-builder /out/dbstudio /usr/local/bin/dbstudio

USER dbstudio
ENV TZ=Asia/Shanghai
EXPOSE 8520
VOLUME ["/data", "/app/uploads"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8520/api/v1/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["dbstudio"]
CMD ["serve", "--addr", "0.0.0.0:8520", "--data-dir", "/data"]

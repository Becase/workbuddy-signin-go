# ---- 构建阶段：静态编译，零外部依赖（纯 Go 标准库） ----
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
WORKDIR /src

COPY go.mod ./
RUN go mod download

COPY *.go ./
COPY static ./static

ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -buildid=" -o /out/workbuddy-signin-go .

# ---- 运行阶段：alpine 基础镜像，镜像体积约 16MB ----
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata su-exec \
  && adduser -D -u 10001 signin \
  && mkdir -p /app/data /app/data/logs /app/data/auth /app/data/accounts \
             /app/data/xdg/CodeBuddyExtension/Data/Public/auth \
  && chown -R signin:signin /app

COPY --from=build /out/workbuddy-signin-go /usr/local/bin/workbuddy-signin-go
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod 755 /usr/local/bin/docker-entrypoint.sh

WORKDIR /app
ENV DATA_DIR=/app/data \
    WEB_PORT=8080 \
    LOG_RETENTION_DAYS=30 \
    TZ=Asia/Shanghai

VOLUME ["/app/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/api/health >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["workbuddy-signin-go"]

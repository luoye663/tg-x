FROM python:3.12-slim-bookworm AS xray
ADD --checksum=sha256:b651f7e1d9966ee2c1b1ee1bf8b52c72771824d3065dce96bbc8bcc19ed95f82 https://github.com/XTLS/Xray-core/releases/download/v26.11.9/Xray-linux-64.zip /tmp/xray.zip
RUN python -c "import zipfile; zipfile.ZipFile('/tmp/xray.zip').extract('xray', '/')" && chmod 755 /xray

FROM node:24-bookworm-slim AS ui
WORKDIR /src
COPY web/package*.json ./
RUN npm ci --no-audit --no-fund
COPY web/ .
RUN npm run build

FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal/ ./internal/
COPY --from=ui /src/dist ./web/dist
# 将测试和编译缓存保存在中间层，修改版本号时复用已验证的依赖和源码。
RUN test "$(go env GOARCH)" = amd64 && go test -trimpath ./...
ARG VERSION=dev
ARG REVISION=unknown
RUN go build -trimpath -ldflags="-s -w -X tg-x/internal/app.version=${VERSION} -X tg-x/internal/app.revision=${REVISION}" -o /tg-x .

FROM rclone/rclone:1.73.2 AS rclone
FROM python:3.12-slim-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg chromium && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /app/requirements.txt
RUN pip install --no-cache-dir -r /app/requirements.txt && yt-dlp --version && gallery-dl --version
COPY --from=rclone /usr/local/bin/rclone /usr/local/bin/rclone
COPY --from=xray /xray /usr/local/bin/xray
COPY --from=build /tg-x /app/tg-x
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/luoye663/tg-x" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"
WORKDIR /app
ENV TGX_ADDR=:8080 TGX_ROOT=/downloads TGX_DATA=/data HOME=/tmp
EXPOSE 8080
ENTRYPOINT ["/app/tg-x"]

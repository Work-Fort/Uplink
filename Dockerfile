# SPDX-License-Identifier: Apache-2.0
FROM --platform=$BUILDPLATFORM node:26-alpine AS web
WORKDIR /src/web
RUN npm install -g pnpm@12
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags ui -trimpath \
    -ldflags "-s -w -X main.Version=${VERSION}" -o /out/uplink ./cmd/uplink

FROM alpine:3.25
RUN apk add --no-cache ca-certificates \
    && addgroup -g 10001 -S uplink \
    && adduser -u 10001 -S -G uplink -H uplink \
    && install -d -o uplink -g uplink -m 0700 /data
COPY --from=build /out/uplink /usr/local/bin/uplink
USER 10001:10001
ENV UPLINK_BIND=0.0.0.0 \
    UPLINK_PORT=17600 \
    UPLINK_DB=/data/uplink.db
VOLUME /data
EXPOSE 17600
HEALTHCHECK --interval=30s --timeout=5s \
    CMD wget -q -O /dev/null "http://127.0.0.1:${UPLINK_PORT}/v1/health" || exit 1
ENTRYPOINT ["uplink"]
CMD ["daemon"]

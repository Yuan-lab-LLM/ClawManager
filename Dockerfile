FROM --platform=$BUILDPLATFORM node:24-alpine AS hermes-desktop-deps

WORKDIR /app
RUN apk add --no-cache git
COPY hermes-desktop-web/package*.json ./hermes-desktop-web/
RUN --mount=type=cache,id=clawmanager-hermes-npm,target=/root/.npm,sharing=locked npm ci --prefix hermes-desktop-web --ignore-scripts

FROM hermes-desktop-deps AS hermes-desktop-builder
COPY hermes-desktop-web/ ./hermes-desktop-web/
COPY backend/internal/services/native_preview_bridge.js ./backend/internal/services/native_preview_bridge.js
RUN node hermes-desktop-web/scripts/build.mjs

FROM --platform=$BUILDPLATFORM node:24-alpine AS frontend-builder

WORKDIR /app/frontend

COPY frontend/package*.json ./
RUN npm ci

COPY frontend/ ./
COPY backend/internal/teampresentation/catalog.json /app/backend/internal/teampresentation/catalog.json
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26.1-alpine AS backend-builder

WORKDIR /app/backend

ARG TARGETOS
ARG TARGETARCH

ARG GOPROXY
ARG GOSUMDB
ARG GOFLAGS
ENV GOFLAGS=${GOFLAGS}

RUN apk add --no-cache git

COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./
ARG VERSION=dev
ARG VCS_REF=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false \
    -ldflags="-s -w -buildid= -X clawreef/internal/buildinfo.Version=${VERSION} -X clawreef/internal/buildinfo.Commit=${VCS_REF} -X clawreef/internal/buildinfo.BuildTime=${BUILD_DATE}" \
    -o /out/clawreef-server ./cmd/server \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/clawreef-northbound-gateway ./cmd/northbound-gateway \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-controller ./cmd/system-backup-controller \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-artifact ./cmd/system-backup-artifact \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-trial-import ./cmd/system-backup-trial-import \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-trial-prepare ./cmd/system-backup-trial-prepare \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-trial-reprepare ./cmd/system-backup-trial-reprepare \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-trial-cleanup ./cmd/system-backup-trial-cleanup \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/system-backup-migrate ./cmd/system-backup-migrate \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/runtime-eviction-helper ./cmd/runtime-eviction-helper

COPY tools/runtime-template-hash/ /app/tools/runtime-template-hash/
RUN cd /app/tools/runtime-template-hash \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/cm-runtime-template-hash-v1.35 . \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -modfile=go.v1.31.14.mod -trimpath -buildvcs=false \
        -ldflags="-s -w -buildid= -X main.controllerVersion=v1.31.14" -o /out/cm-runtime-template-hash-v1.31.14 .

FROM nginx:1.27-alpine

# nginx-module-njs provides ngx_http_js_module.so, loaded by nginx.conf to run
# the desktop access-token verification (tools/images/nginx/njs/desktop_auth.js).
RUN apk add --no-cache dumb-init openssl nginx-module-njs sqlite

WORKDIR /app

COPY --from=backend-builder /out/clawreef-server /usr/local/bin/clawreef-server
COPY --from=backend-builder /out/clawreef-northbound-gateway /usr/local/bin/clawreef-northbound-gateway
COPY --from=backend-builder /out/system-backup-controller /usr/local/bin/system-backup-controller
COPY --from=backend-builder /out/system-backup-artifact /usr/local/bin/system-backup-artifact
COPY --from=backend-builder /out/system-backup-trial-import /usr/local/bin/system-backup-trial-import
COPY --from=backend-builder /out/system-backup-trial-prepare /usr/local/bin/system-backup-trial-prepare
COPY --from=backend-builder /out/system-backup-trial-reprepare /usr/local/bin/system-backup-trial-reprepare
COPY --from=backend-builder /out/system-backup-trial-cleanup /usr/local/bin/system-backup-trial-cleanup
COPY --from=backend-builder /out/system-backup-migrate /usr/local/bin/system-backup-migrate
COPY --from=backend-builder /out/runtime-eviction-helper /usr/local/bin/runtime-eviction-helper
COPY --from=backend-builder --chmod=0755 /out/cm-runtime-template-hash-v1.35 /usr/local/bin/cm-runtime-template-hash-v1.35
COPY --from=backend-builder --chmod=0755 /out/cm-runtime-template-hash-v1.31.14 /usr/local/bin/cm-runtime-template-hash-v1.31.14
COPY --from=frontend-builder /app/frontend/dist /usr/share/nginx/html
COPY --from=hermes-desktop-builder /app/frontend/public/hermes-desktop-web /usr/share/nginx/html/hermes-desktop-web
COPY tools/images/nginx/nginx.conf /etc/nginx/nginx.conf
COPY tools/images/nginx/njs/desktop_auth.js /etc/nginx/njs/desktop_auth.js
COPY tools/images/container/start.sh /app/start.sh

RUN chmod +x /app/start.sh \
    && mkdir -p /etc/nginx/tls /var/log/clawreef

EXPOSE 8443 9443

ENTRYPOINT ["dumb-init", "--"]
CMD ["/app/start.sh"]

# syntax=docker/dockerfile:1

# ---- Build (läuft auf der Build-Plattform, kompiliert per Cross-Compile) ----
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/melder-server ./cmd/melder-server \
 && mkdir -p /out/data

# ---- Laufzeit: statische Binary, keine Shell, kein Paketmanager ----
FROM gcr.io/distroless/static-debian12
ARG VERSION=dev
LABEL org.opencontainers.image.title="melder-server" \
      org.opencontainers.image.description="Meldungen per Server-Sent Events an Windows-Clients pushen" \
      org.opencontainers.image.source="https://github.com/allgrinder/Melder" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/melder-server /melder-server
COPY --from=build --chown=65532:65532 /out/data /data
# Der Prozess startet als root, übergibt /data an PUID:PGID und gibt die
# root-Rechte sofort und dauerhaft ab (Standard 65532, Unraid: 99:100).
ENV MELDER_ADDR=:8080 \
    MELDER_DB_PATH=/data/melder.db \
    PUID=65532 \
    PGID=65532
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/melder-server", "healthcheck"]
ENTRYPOINT ["/melder-server"]

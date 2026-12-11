# syntax=docker/dockerfile:1

# ---- Build ----
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/melder-server ./cmd/melder-server \
 && mkdir -p /out/data

# ---- Laufzeit: statische Binary, kein Shell, kein Paketmanager ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/melder-server /melder-server
# /data gehört dem nonroot-Benutzer, damit ein neues Volume beschreibbar ist.
COPY --from=build --chown=65532:65532 /out/data /data
ENV MELDER_ADDR=:8080 \
    MELDER_DB_PATH=/data/melder.db
VOLUME /data
EXPOSE 8080
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/melder-server", "healthcheck"]
ENTRYPOINT ["/melder-server"]

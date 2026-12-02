# One image recipe for every binary: pick it with --build-arg SERVICE=...
# (ingest-api, processor, or shotctl for migrations as a Cloud Run job).
ARG GO_VERSION=1.27.4

FROM golang:${GO_VERSION} AS build
WORKDIR /src
# Download modules in their own layer so code changes reuse the cache.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG SERVICE
# CGO_ENABLED=0 gives a static binary that runs on an image with no libc.
RUN test -n "$SERVICE" && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

# distroless/static: CA certificates and tzdata, no shell, runs as nonroot.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]

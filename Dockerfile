# One image holds every binary; the platform picks one with its command:
#   /usr/local/bin/ingest-api, /usr/local/bin/processor, or
#   /usr/local/bin/shotctl migrate (migrations, e.g. as a Cloud Run job).
# Building all three keeps one recipe for every host: Cloud Run sets the
# command per service, a Vercel daemon sets it in vercel.json.
ARG GO_VERSION=1.27.4

FROM golang:${GO_VERSION} AS build
WORKDIR /src
# Download modules in their own layer so code changes reuse the cache.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# CGO_ENABLED=0 gives static binaries that run on an image with no libc.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/ingest-api ./cmd/processor ./cmd/shotctl

# distroless/static: CA certificates and tzdata, no shell, runs as nonroot.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ /usr/local/bin/
USER nonroot:nonroot
# No default command: running the image without one is a mistake.

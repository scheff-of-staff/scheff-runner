# syntax=docker/dockerfile:1
# Static binary on distroless. Compose sets `user: "1000:1000"` so the
# runner writes vault files with the same ownership as n8n.
FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/scheff-runner ./cmd/scheff-runner

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/scheff-of-staff/scheff-runner" \
      org.opencontainers.image.description="Research orchestrator for Scheff of Staff" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/scheff-runner /scheff-runner
EXPOSE 8080
ENTRYPOINT ["/scheff-runner"]

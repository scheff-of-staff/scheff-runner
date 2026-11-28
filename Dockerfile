# syntax=docker/dockerfile:1
# Static binary on distroless. Compose sets `user: "1000:1000"` so the
# runner writes vault files with the same ownership as n8n.
FROM golang:1.26.11-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/scheff-runner ./cmd/scheff-runner

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/scheff-runner /scheff-runner
EXPOSE 8080
ENTRYPOINT ["/scheff-runner"]

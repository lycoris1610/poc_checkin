# syntax=docker/dockerfile:1

# ---- build ----
FROM golang:1.26-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates

# Cache dependencies. go.sum is optional on the very first build; commit it afterwards.
COPY go.mod go.sum* ./
RUN go mod download || true

COPY . .
# Extra Go build tags. Empty for production; docker-compose passes "swagger" for local dev.
ARG GO_TAGS=""
RUN go mod tidy && \
    CGO_ENABLED=0 GOOS=linux go build -tags "${GO_TAGS}" -trimpath -ldflags="-s -w" -o /out/api ./cmd/api
# The photo volume mounts here. Creating it in the image, owned by nonroot,
# makes a new named volume start out writable by the API.
RUN mkdir -p /out/data/uploads

# ---- run ----
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/api /app/api
COPY --from=build --chown=65532:65532 /out/data /app/data
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/app/api"]
CMD ["serve"]

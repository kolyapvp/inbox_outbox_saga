FROM golang:1.26-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Build all services
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/main-api ./cmd/api && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/main-worker ./cmd/worker && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/main-consumer ./cmd/consumer && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/main-payment ./cmd/payment && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/main-ticket ./cmd/ticket

FROM alpine:3.21

RUN apk add --no-cache ca-certificates && \
    addgroup -S app && adduser -S -G app app

WORKDIR /app

# Copy all binaries
COPY --from=builder /app/main-api .
COPY --from=builder /app/main-worker .
COPY --from=builder /app/main-consumer .
COPY --from=builder /app/main-payment .
COPY --from=builder /app/main-ticket .

# Copy example config and migrations (mount production config via secret/env)
COPY --from=builder /app/config.example.yaml ./config.yaml
COPY --from=builder /app/migrations ./migrations

USER app

# Expose API port
EXPOSE 8080

# Default command (overridden by docker-compose)
CMD ["./main-api"]

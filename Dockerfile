# Build stage
FROM golang:1.22-alpine AS builder

WORKDIR /app

# Copy go mod files
COPY go.mod go.sum* ./

# Download dependencies
RUN go mod download || true

# Copy source
COPY *.go ./

# Build binary
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o neolink-proxy .

# Runtime stage
FROM alpine:3.20

# Add ca-certificates for HTTPS
RUN apk --no-cache add ca-certificates tzdata

# Create non-root user
RUN adduser -D -u 1000 proxy
USER proxy

# Copy binary
COPY --from=builder /app/neolink-proxy /usr/local/bin/

# Expose ports
EXPOSE 4441 4442

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -qO- http://localhost:4442/health || exit 1

ENTRYPOINT ["neolink-proxy"]

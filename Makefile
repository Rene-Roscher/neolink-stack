.PHONY: build run test docker clean help

# Default target
help:
	@echo "Neolink RTSP Proxy"
	@echo ""
	@echo "Targets:"
	@echo "  build     - Build the binary"
	@echo "  run       - Run locally"
	@echo "  test      - Run tests"
	@echo "  docker    - Build Docker image"
	@echo "  up        - Start with docker compose"
	@echo "  down      - Stop docker compose"
	@echo "  logs      - Show logs"
	@echo "  status    - Check proxy status"
	@echo "  clean     - Remove build artifacts"

# Build
build:
	go build -ldflags="-s -w" -o neolink-proxy .

# Run locally
run: build
	./neolink-proxy -source "rtsp://127.0.0.1:4440/hofplatz/mainStream"

# Test
test:
	go test -v ./...

# Build Docker image
docker:
	docker build -t neolink-proxy:latest .

# Docker Compose up
up:
	docker compose up --build -d

# Docker Compose down
down:
	docker compose down

# Show logs
logs:
	docker compose logs -f

# Proxy logs only
logs-proxy:
	docker compose logs -f proxy

# Check status
status:
	@curl -s http://localhost:4442/status | jq . || curl -s http://localhost:4442/status

# Health check
health:
	@curl -s http://localhost:4442/health && echo ""

# Test RTSP stream
test-stream:
	ffplay -rtsp_transport tcp rtsp://127.0.0.1:4441/stream

# Test source directly
test-source:
	ffplay -rtsp_transport tcp rtsp://127.0.0.1:4440/hofplatz/mainStream

# Clean
clean:
	rm -f neolink-proxy
	docker compose down -v --rmi local 2>/dev/null || true

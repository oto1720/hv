.PHONY: web build test

# vite empties dist/ on build; .gitkeep keeps the embed pattern valid in a fresh clone.
web:
	cd web && npm ci && npm run build
	touch web/dist/.gitkeep

build: web
	go build -o hv ./cmd/hv

test:
	go vet ./...
	go test ./...

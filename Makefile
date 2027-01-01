.PHONY: build test test-all test-integration test-e2e coverage coverage-e2e coverage-all

COVER_PKGS := ./internal/...
MODULE_PREFIX := github.com/hstarorg/pg-one/

build:
	pnpm --dir web build
	go build -tags embedweb -o pg-one ./cmd/pg-one

test-integration:
	@if [ -n "$(PGONE_TEST_COVERAGE_DIR)" ]; then \
		mkdir -p "$(PGONE_TEST_COVERAGE_DIR)"; \
		for pkg in $$(go list -f '{{if or (gt (len .TestGoFiles) 0) (gt (len .XTestGoFiles) 0)}}{{.ImportPath}}{{end}}' ./tests/integration/...); do \
			go test -race -v -cover -coverpkg=$(COVER_PKGS) "$$pkg" -args -test.gocoverdir="$(PGONE_TEST_COVERAGE_DIR)" || exit 1; \
		done; \
	else \
		go test -race -v ./tests/integration/...; \
	fi

test-e2e:
	pnpm --dir tests/e2e test

test: test-integration

test-all: test-integration test-e2e

coverage:
	@rm -rf .coverage && mkdir -p .coverage/raw
	@$(MAKE) --no-print-directory test-integration PGONE_TEST_COVERAGE_DIR="$(CURDIR)/.coverage/raw"
	@go tool covdata textfmt -i=".coverage/raw" -o=".coverage/coverage.out"
	@go tool cover -html=".coverage/coverage.out" -o=".coverage/coverage.html"
	@echo ""
	@echo "=== Package Statement Coverage ==="
	@go tool covdata percent -i=".coverage/raw" | sed 's|$(MODULE_PREFIX)||'
	@go tool cover -func=".coverage/coverage.out" | awk '/^total:/ {printf "Total: %s\n", $$3}'
	@echo "HTML report: .coverage/coverage.html"

coverage-e2e:
	pnpm --dir tests/e2e run test:coverage

coverage-all: coverage coverage-e2e

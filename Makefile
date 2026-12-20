.PHONY: behavior-contract-check check contract-check contract-release-check coverage dev docker format-check frontend-check frontend-watch install-playwright lint security server storybook storybook-build test workflow-check

GO ?= GOWORK=off go
CINEKO_LOCAL_DATA_DIR ?= $(if $(strip $(CINEKO_DATA_DIR)),$(CINEKO_DATA_DIR),$(HOME)/cineko)
PLAYWRIGHT_DRIVER_VERSION ?= $(shell bash scripts/playwright-version.sh driver)
PLAYWRIGHT_ROOT ?= $(CINEKO_LOCAL_DATA_DIR)/runtime/playwright
PLAYWRIGHT_DRIVER_DIR ?= $(PLAYWRIGHT_ROOT)/driver/$(PLAYWRIGHT_DRIVER_VERSION)
PLAYWRIGHT_BROWSERS_DIR ?= $(PLAYWRIGHT_ROOT)/browsers
CINEKO_TMP_DIR ?= $(CINEKO_LOCAL_DATA_DIR)/tmp
GOLANGCI_LINT_VERSION ?= v2.16.0
GOVULNCHECK_VERSION ?= v1.6.0
ACTIONLINT_VERSION ?= v1.7.10
NPM ?= npx --yes npm@12.0.2
VERSION ?= $(shell cat VERSION)
GO_FILES := $(shell find . -maxdepth 1 -name '*.go' -type f) $(shell find internal -name '*.go' -type f)

install-playwright:
	mkdir -p "$(PLAYWRIGHT_DRIVER_DIR)" "$(PLAYWRIGHT_BROWSERS_DIR)" "$(CINEKO_TMP_DIR)"
	PLAYWRIGHT_DRIVER_PATH="$(PLAYWRIGHT_DRIVER_DIR)" \
		PLAYWRIGHT_BROWSERS_PATH="$(PLAYWRIGHT_BROWSERS_DIR)" \
		TMPDIR="$(CINEKO_TMP_DIR)" \
		$(GO) run github.com/mxschmitt/playwright-go/cmd/playwright@$$(bash scripts/playwright-version.sh go) install chromium

# The client serves its UI over HTTP. The Docker image runs this binary.
server:
	CGO_ENABLED=0 $(GO) build -mod=vendor -trimpath \
		-ldflags "-s -w -X main.clientVersion=$(VERSION)" -o build/bin/cineko-server .

docker:
	docker build --build-arg VERSION=$(VERSION) -t cineko-server:$(VERSION) .

# Runs the server against the embedded UI at CINEKO_SERVER_LISTEN (default
# 127.0.0.1:8787). Run `make frontend-watch` alongside it to rebuild the UI;
# a rebuilt UI is embedded on the next restart.
dev: install-playwright
	mkdir -p "$(CINEKO_LOCAL_DATA_DIR)" "$(CINEKO_TMP_DIR)"
	CINEKO_DATA_DIR="$(CINEKO_LOCAL_DATA_DIR)" \
		CINEKO_PLAYWRIGHT_DRIVER_PATH="$(PLAYWRIGHT_DRIVER_DIR)" \
		PLAYWRIGHT_DRIVER_PATH="$(PLAYWRIGHT_DRIVER_DIR)" \
		PLAYWRIGHT_BROWSERS_PATH="$(PLAYWRIGHT_BROWSERS_DIR)" \
		TMPDIR="$(CINEKO_TMP_DIR)" \
		$(GO) run -mod=vendor .

frontend-watch:
	$(NPM) --prefix frontend run dev

format-check:
	@test -z "$$(gofmt -l $(GO_FILES))" || (gofmt -l $(GO_FILES) && exit 1)

lint: format-check
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

security:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...
	$(NPM) --prefix frontend audit --audit-level=moderate

coverage:
	bash scripts/unit-coverage.sh

test: install-playwright
	CINEKO_DATA_DIR="$(CINEKO_LOCAL_DATA_DIR)" \
		CINEKO_PLAYWRIGHT_DRIVER_PATH="$(PLAYWRIGHT_DRIVER_DIR)" \
		PLAYWRIGHT_DRIVER_PATH="$(PLAYWRIGHT_DRIVER_DIR)" \
		PLAYWRIGHT_BROWSERS_PATH="$(PLAYWRIGHT_BROWSERS_DIR)" \
		TMPDIR="$(CINEKO_TMP_DIR)" \
		$(GO) test -mod=vendor -race ./... github.com/cineko-org/probe/v2/internal/provider/cgv github.com/cineko-org/probe/v2/internal/egress github.com/cineko-org/probe/v2/probe

frontend-check:
	$(NPM) --prefix frontend run check

storybook:
	$(NPM) --prefix frontend run storybook

storybook-build:
	$(NPM) --prefix frontend run storybook:build

SHELL_SCRIPTS := scripts/configure-ubuntu-mirror.sh scripts/playwright-version.sh scripts/unit-coverage.sh scripts/verify-behavior-contract.sh scripts/verify-release-please-pr.sh docker/entrypoint.sh

workflow-check:
	$(GO) run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION) .github/workflows/*.yml
	bash -n $(SHELL_SCRIPTS)
	shellcheck $(SHELL_SCRIPTS)

contract-check:
	@! grep -Eq '^replace github.com/cineko-org/(contracts/v3|probe/v2)' go.mod
	grep -Eq '^# github.com/cineko-org/contracts/v3 v3.8.0$$' vendor/modules.txt
	grep -Eq '^# github.com/cineko-org/probe/v2 v2.9.0$$' vendor/modules.txt

contract-release-check: contract-check

behavior-contract-check:
	bash scripts/verify-behavior-contract.sh

check: lint security coverage test frontend-check workflow-check contract-check behavior-contract-check
	node --test internal/adapters/cgv/browser_window_control.test.cjs
	node --check internal/interfaces/webui/assets/app.js

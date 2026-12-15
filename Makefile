CI_TARGETS := lint test coverage
COVERAGE_MIN := 90
# Tools that spawn Go must find the same executable as mise, even if the
# host's PATH already contains a different Go installation.
RUN := mise exec -- sh -c 'export PATH="$$GOROOT/bin:$$PATH"; exec "$$@"' etler

default: ci

ci: $(CI_TARGETS)

lint:
	@$(RUN) golangci-lint run -v -c .golangci.yml --timeout 10m && \
		(cd elasticapm && $(RUN) golangci-lint run -v -c ../.golangci.yml --timeout 10m) && \
		echo "Lint OK"

test:
	@$(RUN) configurer version
	@$(RUN) go test -timeout 30s -short -v -race -cover -coverprofile=coverage.out ./... && \
		(cd elasticapm && $(RUN) go test -timeout 60s -short -v -race -cover ./...) && \
		echo "Test OK"

coverage:
	@report=$$($(RUN) go tool cover -func=coverage.out) && \
		printf '%s\n' "$$report" | awk -v min=$(COVERAGE_MIN) '$$1 == "total:" { found=1; gsub("%","",$$3); if ($$3+0 < min) { printf "Coverage %.1f%% is BELOW the minimum %d%%\n", $$3, min; exit 1 } printf "Coverage OK: %.1f%% (minimum %d%%)\n", $$3, min } END { if (!found) exit 1 }'

deps:
	@mise install

doc:
	@echo "Open localhost:6060/pkg/github.com/thalesfsp/etler/v5/ in your browser"
	@$(RUN) go run golang.org/x/tools/cmd/godoc@v0.36.0 -http :6060

.NOTPARALLEL:
.PHONY: default ci $(CI_TARGETS) deps doc

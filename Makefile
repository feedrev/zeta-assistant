GO ?= go
PYTHON ?= python3

.DEFAULT_GOAL := help

export GOPROXY := off
export GOTOOLCHAIN := local
export CGO_ENABLED := 0

.PHONY: help package-windows package-linux package-macos-amd64 package-macos-arm64 test clean test-live

help:
	@printf '%s\n' \
	  'make test                 - offline Go tests' \
	  'make test-live            - live tests on a prepared test instance' \
	  'make package-windows      - compile and package Windows amd64 ZIP' \
	  'make package-linux        - compile and package Linux amd64 ZIP' \
	  'make package-macos-amd64  - compile and package macOS Intel ZIP' \
	  'make package-macos-arm64  - compile and package macOS Apple Silicon ZIP' \
	  'make clean                - remove known package outputs'

package-windows:
	$(PYTHON) scripts/package_plugin.py package --platform windows-amd64 --go "$(GO)"

package-linux:
	$(PYTHON) scripts/package_plugin.py package --platform linux-amd64 --go "$(GO)"

package-macos-amd64:
	$(PYTHON) scripts/package_plugin.py package --platform darwin-amd64 --go "$(GO)"

package-macos-arm64:
	$(PYTHON) scripts/package_plugin.py package --platform darwin-arm64 --go "$(GO)"

test:
	ZETA_LIVE_TEST=0 "$(GO)" test -mod=readonly ./...

clean:
	$(PYTHON) scripts/package_plugin.py clean

test-live:
	GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=0 ZETA_LIVE_TEST=1 go test ./tests/live -count=1 -v -timeout=3m

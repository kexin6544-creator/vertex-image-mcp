VERSION ?= 0.1.0
OS := $(shell go env GOOS)
ARCH := $(shell go env GOARCH)
DIST_NAME := vertex-image-mcp-$(VERSION)-$(OS)-$(ARCH)

.PHONY: build test install package npm-build clean

build:
	mkdir -p bin
	cd cmd-nanobanana && go build -ldflags "-X main.version=$(VERSION)" -o ../bin/vertex-image-mcp .

test:
	cd cmd-nanobanana && go test -v -failfast -run "TestListModelsAndGetParameters|TestStrictValidationRejectsUnsupportedParams|TestEstimateCostAndExecutionGuard" .

install: build
	chmod +x install.sh
	./install.sh

package: build
	chmod +x install.sh
	rm -rf dist/$(DIST_NAME) dist/$(DIST_NAME).tar.gz
	mkdir -p dist/$(DIST_NAME)/bin
	cp bin/vertex-image-mcp dist/$(DIST_NAME)/bin/
	cp install.sh README.md config.env.example dist/$(DIST_NAME)/
	tar -czf dist/$(DIST_NAME).tar.gz -C dist $(DIST_NAME)
	@echo "Packaged shareable archive -> dist/$(DIST_NAME).tar.gz"

npm-build:
	chmod +x scripts/build-npm.sh
	VERSION=$(VERSION) ./scripts/build-npm.sh

clean:
	rm -rf bin dist npm/platforms

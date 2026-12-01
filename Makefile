BINARY     := orbit
INSTALL_DIR := $(HOME)/.local/bin
GO         ?= go
GOFLAGS    ?=

.PHONY: all build test vet install clean

all: build

build:
	$(GO) build $(GOFLAGS) -o $(BINARY) ./cmd/orbit

vet:
	$(GO) vet ./...

test: vet
	$(GO) test ./...

install: build
	@mkdir -p "$(INSTALL_DIR)"
	install -m 0755 $(BINARY) "$(INSTALL_DIR)/$(BINARY)"
	@echo "Installed $(INSTALL_DIR)/$(BINARY)"

clean:
	rm -f $(BINARY)

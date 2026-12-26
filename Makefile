.PHONY: build tidy lint test vuln test-integration vm-image vm

OS ?= debian-13
ARCH ?= $(if $(filter x86_64,$(shell uname -m)),amd64,arm64)
PARALLEL ?= 4
N ?= 1
ONLINE ?=
MEM ?= 1G
DISK ?= 8G
FORWARD ?=
RUN ?=
VERBOSE ?=
TIMEOUT ?= $(if $(value RUN),10m,30m)
CACHE := $(HOME)/.cache/winch
HELPERS := internal/remote/helpers
IMAGE := $(CACHE)/$(OS)-$(ARCH).qcow2
IMAGE_URL.debian-13 := https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-$(ARCH).qcow2
IMAGE_URL.ubuntu-24.04 := https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-$(ARCH).img
IMAGE_URL.ubuntu-26.04 := https://cloud-images.ubuntu.com/resolute/current/resolute-server-cloudimg-$(ARCH).img
VMENV := WINCH_VM_OS=$(OS) WINCH_VM_IMAGE=$(IMAGE) WINCH_VM_ARCH=$(ARCH) WINCH_VM_CACHE=$(CACHE) WINCH_VM_ONLINE=$(ONLINE) WINCH_VM_MEM=$(MEM) WINCH_VM_DISK=$(DISK)

# The helpers are built first: winch embeds them.
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o $(HELPERS)/x86_64 ./cmd/winch-helper
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o $(HELPERS)/aarch64 ./cmd/winch-helper
	gzip -9nf $(HELPERS)/x86_64 $(HELPERS)/aarch64
	go build -o bin/winch ./cmd/winch

tidy:
	go mod tidy
	go fix ./...
	golangci-lint fmt

lint:
	golangci-lint run

test:
	go test -race -timeout 5m ./...

vuln:
	govulncheck ./...

test-integration: build vm-image
	$(VMENV) WINCH_BIN=$(CURDIR)/bin/winch go test $(if $(VERBOSE),-v) -count=1 -parallel $(PARALLEL) -timeout $(TIMEOUT) $(if $(value RUN),-run "$$RUN") ./test/...

vm-image: $(IMAGE)

$(IMAGE):
	$(if $(IMAGE_URL.$(OS)),,$(error OS=$(OS): use debian-13, ubuntu-24.04, or ubuntu-26.04))
	mkdir -p $(CACHE)
	curl -fL -o $@.part $(IMAGE_URL.$(OS))
	mv $@.part $@

vm: vm-image
	$(VMENV) WINCH_VM_FORWARD="$$FORWARD" go run ./internal/vmtest/vmrun -n $(N)

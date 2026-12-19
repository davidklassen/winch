ARCH ?= arm64
OS ?= debian-13
PARALLEL ?= 4
N ?= 1
ONLINE ?=
MEM ?= 1G
DISK ?= 8G
FORWARD ?=
RUN ?=
PKG ?= ./...
VERBOSE ?=
TIMEOUT ?= $(if $(value RUN),10m,30m)
CACHE := $(HOME)/.cache/winch
IMAGE := $(CACHE)/$(OS)-$(ARCH).qcow2
IMAGE_URL.debian-13 := https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-$(ARCH).qcow2
IMAGE_URL.ubuntu-24.04 := https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-$(ARCH).img
IMAGE_URL.ubuntu-26.04 := https://cloud-images.ubuntu.com/resolute/current/resolute-server-cloudimg-$(ARCH).img
VMENV := WINCH_BIN=$(CURDIR)/bin/winch WINCH_VM_OS=$(OS) WINCH_VM_IMAGE=$(IMAGE) WINCH_VM_ARCH=$(ARCH) WINCH_VM_CACHE=$(CACHE) WINCH_VM_ONLINE=$(ONLINE) WINCH_VM_MEM=$(MEM) WINCH_VM_DISK=$(DISK) WINCH_VM_FORWARD='$(FORWARD)'

.PHONY: build helpers tidy lint test test-integration test-repo release-check vm-image vm

build: helpers
	go build -o bin/winch ./cmd/winch

helpers:
	set -e; for a in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$a go build -trimpath -ldflags=-s -o bin/helper-linux-$$a ./cmd/winch-helper; \
		gzip -9 -n -c bin/helper-linux-$$a > internal/helperbin/bin/helper-linux-$$a.gz; \
		sha256sum bin/helper-linux-$$a > internal/helperbin/bin/helper-linux-$$a.sha256; \
	done

tidy:
	go mod tidy
	golangci-lint fmt

lint: helpers
	golangci-lint run ./...

test: helpers
	go test -race $(if $(value RUN),-run '$(value RUN)') $(PKG)

test-integration: build vm-image
	$(VMENV) go test $(if $(VERBOSE),-v) -count=1 -parallel $(PARALLEL) -timeout $(TIMEOUT) $(if $(value RUN),-run '$(value RUN)') ./test/...

release-check:
	goreleaser check
	goreleaser release --snapshot --clean
	go test -tags release ./release/

test-repo: build vm-image
	$(VMENV) go run ./internal/vmtest/vmrun -refresh

vm-image: $(IMAGE)

$(IMAGE):
	mkdir -p $(dir $@)
	$(if $(IMAGE_URL.$(OS)),,$(error OS=$(OS): use debian-13, ubuntu-24.04, or ubuntu-26.04))
	curl -fL -o $@.part $(IMAGE_URL.$(OS))
	mv $@.part $@

vm: build vm-image
	$(VMENV) go run ./internal/vmtest/vmrun -n $(N)

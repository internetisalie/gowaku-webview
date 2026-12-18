SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

CEF_NAME := cef_binary_158.0.7+g8900448+chromium-158.0.8127.108_linux64_minimal
CEF_SHA256 := c3000d1c405d083ecc8607908a1c211a1ea069c208a129de32d1fdf462381085
NANOPB_VER := 0.4.9.1
NANOPB_NAME := nanopb-$(NANOPB_VER)-linux-x86

CACHE_DIR := $(or $(XDG_CACHE_HOME),$(HOME)/.cache)/gowaku-webview
CEF_DIR ?= $(CACHE_DIR)/$(CEF_NAME)
NANOPB_DIR ?= $(CACHE_DIR)/$(NANOPB_NAME)
GEN_DIR := helper/cef/gen
OUT_DIR ?= bin/cef-runtime
CC ?= cc

.PHONY: test cef nanopb generate helper harness build check-two-views clean

test:
	CGO_ENABLED=0 go test -v ./...

cef:
	@mkdir -p "$(CACHE_DIR)"
	@if [ ! -f "$(CEF_DIR)/include/cef_api_hash.h" ]; then \
	  archive="$(CACHE_DIR)/$(CEF_NAME).tar.bz2"; \
	  if [ ! -f "$$archive" ]; then \
	    curl -fL --retry 3 "https://cef-builds.spotifycdn.com/$(CEF_NAME).tar.bz2" -o "$$archive"; \
	  fi; \
	  echo "$(CEF_SHA256)  $$archive" | sha256sum -c -; \
	  tar xjf "$$archive" -C "$(CACHE_DIR)"; \
	fi

nanopb:
	@mkdir -p "$(CACHE_DIR)"
	@if [ ! -f "$(NANOPB_DIR)/pb_encode.c" ]; then \
	  archive="$(CACHE_DIR)/$(NANOPB_NAME).tar.gz"; \
	  if [ ! -f "$$archive" ]; then \
	    curl -fL --retry 3 "https://jpa.kapsi.fi/nanopb/download/$(NANOPB_NAME).tar.gz" -o "$$archive"; \
	  fi; \
	  tar xzf "$$archive" -C "$(CACHE_DIR)"; \
	fi

generate: nanopb
	@mkdir -p "$(GEN_DIR)"
	"$(NANOPB_DIR)/generator-bin/nanopb_generator" -I proto -D "$(GEN_DIR)" proto/webview.proto

helper: cef generate
	@mkdir -p "$(OUT_DIR)"
	@for f in "$(CEF_DIR)"/Release/* "$(CEF_DIR)"/Resources/*; do \
	  base="$${f##*/}"; \
	  [ -e "$(OUT_DIR)/$$base" ] || ln -s "$$f" "$(OUT_DIR)/$$base"; \
	done
	$(CC) -O2 -Wall -Wextra -D_GNU_SOURCE -DPB_ENABLE_MALLOC \
	  -I"$(CEF_DIR)" -I"$(NANOPB_DIR)" -I"$(GEN_DIR)" \
	  helper/cef/main.c "$(GEN_DIR)/webview.pb.c" \
	  "$(NANOPB_DIR)/pb_common.c" "$(NANOPB_DIR)/pb_encode.c" "$(NANOPB_DIR)/pb_decode.c" \
	  -L"$(CEF_DIR)/Release" -lcef \
	  -Wl,-rpath,'$$ORIGIN' -Wl,--allow-shlib-undefined \
	  -o "$(OUT_DIR)/gowaku-webview-helper"

harness:
	cd examples/two-views && CGO_ENABLED=0 go build -o ../../bin/two-views .

build: helper harness

check-two-views: build
	cd examples/two-views && GOWAKU_WEBVIEW_HELPER="$(CURDIR)/$(OUT_DIR)/gowaku-webview-helper" \
	  TWO_VIEWS_BIN="$(CURDIR)/bin/two-views" \
	  dbus-run-session -- xvfb-run -a go test -v -tags integration -run TestTwoViewsMilestone1 .

clean:
	rm -rf bin "$(GEN_DIR)"

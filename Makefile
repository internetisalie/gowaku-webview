SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

UNAME_S := $(shell uname -s)
CEF_VER := 158.0.7+g8900448+chromium-158.0.8127.108
NANOPB_VER := 0.4.9.1

ifeq ($(UNAME_S),Darwin)
  PLATFORM := darwin-arm64
  TARGET_OS := darwin
  TARGET_ARCH := arm64
  CEF_NAME := cef_binary_$(CEF_VER)_macosarm64_minimal
  CEF_SHA256 := 45a375d112040bd5b1aa38df1dedb6152b5bc44fd5cf5ee5fca85a3050aa7647
  NANOPB_NAME := nanopb-$(NANOPB_VER)-macosx-x86
  SHA256_CMD := shasum -a 256 -c -
else
  PLATFORM := linux-amd64
  TARGET_OS := linux
  TARGET_ARCH := amd64
  CEF_NAME := cef_binary_$(CEF_VER)_linux64_minimal
  CEF_SHA256 := c3000d1c405d083ecc8607908a1c211a1ea069c208a129de32d1fdf462381085
  NANOPB_NAME := nanopb-$(NANOPB_VER)-linux-x86
  SHA256_CMD := sha256sum -c -
endif
RUNTIME_VER ?= cef-158.0.7-r1

CACHE_DIR := $(or $(XDG_CACHE_HOME),$(HOME)/.cache)/gowaku-webview
CEF_DIR ?= $(CACHE_DIR)/$(CEF_NAME)
NANOPB_DIR ?= $(CACHE_DIR)/$(NANOPB_NAME)
GEN_DIR := helper/cef/gen
OUT_DIR ?= bin/cef-runtime
DIST_DIR ?= dist
CC ?= cc

.PHONY: test cef nanopb generate helper harness build run package package-runtime manifest check-two-views check-bundle check-runtime clean

test:
	CGO_ENABLED=0 go test -v ./...

cef:
	@mkdir -p "$(CACHE_DIR)"
	@if [ ! -f "$(CEF_DIR)/include/cef_api_hash.h" ]; then \
	  archive="$(CACHE_DIR)/$(CEF_NAME).tar.bz2"; \
	  if [ ! -f "$$archive" ]; then \
	    echo "Downloading $(CEF_NAME)..."; \
	    curl -fL --retry 3 "https://cef-builds.spotifycdn.com/$(CEF_NAME).tar.bz2" -o "$$archive"; \
	  fi; \
	  if [ -n "$(CEF_SHA256)" ]; then \
	    echo "$(CEF_SHA256)  $$archive" | $(SHA256_CMD); \
	  fi; \
	  echo "Extracting $(CEF_NAME) (this may take 1-2 minutes with bzip2)..."; \
	  if command -v lbzip2 >/dev/null 2>&1; then \
	    tar -I lbzip2 -xf "$$archive" -C "$(CACHE_DIR)"; \
	  elif command -v pbzip2 >/dev/null 2>&1; then \
	    tar -I pbzip2 -xf "$$archive" -C "$(CACHE_DIR)"; \
	  else \
	    tar xjf "$$archive" -C "$(CACHE_DIR)"; \
	  fi; \
	fi

nanopb:
	@mkdir -p "$(CACHE_DIR)"
	@if [ ! -f "$(NANOPB_DIR)/pb_encode.c" ]; then \
	  archive="$(CACHE_DIR)/$(NANOPB_NAME).tar.gz"; \
	  if [ ! -f "$$archive" ]; then \
	    echo "Downloading $(NANOPB_NAME)..."; \
	    curl -fL --retry 3 "https://jpa.kapsi.fi/nanopb/download/$(NANOPB_NAME).tar.gz" -o "$$archive"; \
	  fi; \
	  echo "Extracting $(NANOPB_NAME)..."; \
	  tar xzf "$$archive" -C "$(CACHE_DIR)"; \
	fi

generate: nanopb
	@mkdir -p "$(GEN_DIR)"
	"$(NANOPB_DIR)/generator-bin/nanopb_generator" -I proto -D "$(GEN_DIR)" proto/webview.proto

ifeq ($(UNAME_S),Darwin)
HELPER_APP := $(OUT_DIR)/GowakuWebViewHelper.app
HELPER_BIN := $(HELPER_APP)/Contents/MacOS/GowakuWebViewHelper

helper: cef generate
	@mkdir -p "$(HELPER_APP)/Contents/MacOS" "$(HELPER_APP)/Contents/Frameworks"
	cp packaging/macos/helper-Info.plist "$(HELPER_APP)/Contents/Info.plist"
	rm -rf "$(HELPER_APP)/Contents/Frameworks/Chromium Embedded Framework.framework"
	cp -R "$(CEF_DIR)/Release/Chromium Embedded Framework.framework" "$(HELPER_APP)/Contents/Frameworks/"
	clang -O2 -Wall -Wextra -DPB_ENABLE_MALLOC -DPB_FIELD_32BIT \
	  -I"$(CEF_DIR)" -I"$(NANOPB_DIR)" -I"$(GEN_DIR)" -Ihelper/cef \
	  helper/cef/main.c helper/cef/mac_init.m "$(GEN_DIR)/webview.pb.c" \
	  "$(NANOPB_DIR)/pb_common.c" "$(NANOPB_DIR)/pb_encode.c" "$(NANOPB_DIR)/pb_decode.c" \
	  -F"$(HELPER_APP)/Contents/Frameworks" \
	  -framework "Chromium Embedded Framework" -framework Cocoa \
	  -Wl,-rpath,@executable_path/../Frameworks \
	  -o "$(HELPER_BIN)"
	@for kind in "Renderer" "GPU" "Plugin" "Alerts"; do \
	  name="GowakuWebViewHelper ($$kind)"; \
	  bid="net.internetisalie.gowaku-webview.helper.$$(echo $$kind | tr '[:upper:]' '[:lower:]')"; \
	  app="$(HELPER_APP)/Contents/Frameworks/$$name.app"; \
	  mkdir -p "$$app/Contents/MacOS"; \
	  sed -e "s|@EXEC_NAME@|$$name|g" -e "s|@BUNDLE_ID@|$$bid|g" packaging/macos/subproc-Info.plist > "$$app/Contents/Info.plist"; \
	  clang -O2 -Wall -Wextra -I"$(CEF_DIR)" helper/cef/mac_subproc.c \
	    -F"$(HELPER_APP)/Contents/Frameworks" -framework "Chromium Embedded Framework" \
	    -Wl,-rpath,@executable_path/../../../../Frameworks \
	    -o "$$app/Contents/MacOS/$$name"; \
	  codesign --force --sign - "$$app"; \
	done
	codesign --force --deep --sign - "$(HELPER_APP)"
else
HELPER_BIN := $(OUT_DIR)/gowaku-webview-helper

helper: cef generate
	@mkdir -p "$(OUT_DIR)"
	@for f in "$(CEF_DIR)"/Release/* "$(CEF_DIR)"/Resources/*; do \
	  base="$${f##*/}"; \
	  [ -e "$(OUT_DIR)/$$base" ] || ln -s "$$f" "$(OUT_DIR)/$$base"; \
	done
	$(CC) -O2 -Wall -Wextra -pthread -D_GNU_SOURCE -DPB_ENABLE_MALLOC -DPB_FIELD_32BIT \
	  -I"$(CEF_DIR)" -I"$(NANOPB_DIR)" -I"$(GEN_DIR)" \
	  helper/cef/main.c "$(GEN_DIR)/webview.pb.c" \
	  "$(NANOPB_DIR)/pb_common.c" "$(NANOPB_DIR)/pb_encode.c" "$(NANOPB_DIR)/pb_decode.c" \
	  -L"$(CEF_DIR)/Release" -lcef \
	  -Wl,-rpath,'$$ORIGIN' -Wl,--allow-shlib-undefined \
	  -o "$(HELPER_BIN)"
endif

harness:
	cd examples/two-views && CGO_ENABLED=0 go build -o ../../bin/two-views .

build: helper harness

run: build
	./bin/two-views

# Strips the staged copies of the CEF shared libraries and the helper; the minimal CEF
# distribution's libcef.so carries debug info. The CEF download cache is never touched.
STRIP ?= strip
strip_staged = find $(1) -maxdepth 1 -type f \( -name '*.so' -o -name '*.so.*' -o -name gowaku-webview-helper \) -exec $(STRIP) --strip-unneeded {} +

package: build
	@mkdir -p "$(DIST_DIR)"
	@stage="$(DIST_DIR)/gowaku-webview-$(PLATFORM)"; \
	rm -rf "$$stage"; \
	mkdir -p "$$stage/cef-runtime"; \
	cp bin/two-views "$$stage/two-views"; \
	cp "$(CEF_DIR)/LICENSE.txt" "$(CEF_DIR)/CREDITS.html" "$$stage/cef-runtime/"; \
	if [ "$(UNAME_S)" = "Darwin" ]; then \
	  cp -R "$(HELPER_APP)" "$$stage/cef-runtime/"; \
	else \
	  cp -rL "$(OUT_DIR)"/* "$$stage/cef-runtime/"; \
	  $(call strip_staged,"$$stage/cef-runtime"); \
	fi; \
	tar -C "$(DIST_DIR)" -czf "$(DIST_DIR)/gowaku-webview-$(PLATFORM).tar.gz" "gowaku-webview-$(PLATFORM)"; \
	rm -rf "$$stage"; \
	echo "Packaged $(DIST_DIR)/gowaku-webview-$(PLATFORM).tar.gz"

package-runtime: helper
	@mkdir -p "$(DIST_DIR)"
	@stage="$(DIST_DIR)/runtime-stage-$(PLATFORM)"; \
	rm -rf "$$stage"; \
	mkdir -p "$$stage"; \
	cp "$(CEF_DIR)/LICENSE.txt" "$(CEF_DIR)/CREDITS.html" "$$stage/"; \
	if [ "$(UNAME_S)" = "Darwin" ]; then \
	  cp -R "$(HELPER_APP)" "$$stage/"; \
	else \
	  cp -rL "$(OUT_DIR)"/* "$$stage/"; \
	  $(call strip_staged,"$$stage"); \
	fi; \
	tar -C "$$stage" -czf "$(DIST_DIR)/gowaku-webview-runtime-$(PLATFORM).tar.gz" .; \
	rm -rf "$$stage"; \
	echo "Packaged $(DIST_DIR)/gowaku-webview-runtime-$(PLATFORM).tar.gz"

manifest: package-runtime
	@test -n "$(MANIFEST_PRIV_KEY)" || (echo "Set MANIFEST_PRIV_KEY=<path-to-ed25519-privkey>" >&2; exit 2)
	@test -n "$(MANIFEST_ARCHIVE_URL)" || (echo "Set MANIFEST_ARCHIVE_URL=<https://...>" >&2; exit 2)
	CGO_ENABLED=0 go run ./cmd/gwv-manifest sign \
	  -priv "$(MANIFEST_PRIV_KEY)" \
	  -key-id "$(or $(MANIFEST_KEY_ID),release-v1)" \
	  -version "$(RUNTIME_VER)" \
	  -platform "$(TARGET_OS)" \
	  -arch "$(TARGET_ARCH)" \
	  -cef-version "$(CEF_VER)" \
	  -archive "$(DIST_DIR)/gowaku-webview-runtime-$(PLATFORM).tar.gz" \
	  -url "$(MANIFEST_ARCHIVE_URL)" \
	  -out "$(DIST_DIR)/manifest.json"

check-two-views: build
	cd examples/two-views && GOWAKU_WEBVIEW_HELPER="$(CURDIR)/$(HELPER_BIN)" \
	  TWO_VIEWS_BIN="$(CURDIR)/bin/two-views" \
	  dbus-run-session -- xvfb-run -a go test -count=1 -v -tags integration .

check-bundle: package
	cd examples/two-views && BUNDLE_ARCHIVE="$(CURDIR)/$(DIST_DIR)/gowaku-webview-$(PLATFORM).tar.gz" \
	  dbus-run-session -- xvfb-run -a go test -count=1 -v -tags integration -run TestPackagedBundle .

check-runtime: package-runtime
	cd examples/two-views && RUNTIME_ARCHIVE="$(CURDIR)/$(DIST_DIR)/gowaku-webview-runtime-$(PLATFORM).tar.gz" \
	  dbus-run-session -- xvfb-run -a go test -count=1 -v -tags integration -run TestPhase5RuntimeDistribution .

clean:
	rm -rf bin "$(GEN_DIR)" "$(DIST_DIR)"

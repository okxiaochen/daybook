VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//' || echo 0.1.0-dev)
LDFLAGS := -s -w -X main.Version=$(VERSION)
PLATFORMS := darwin-arm64 darwin-amd64 linux-amd64 linux-arm64
HOST_ARCH := $(shell uname -m | sed 's/x86_64/amd64/')
# Where build products go. A release builds somewhere else, so that it never
# overwrites an app that is running out of dist/.
OUT ?= dist

.PHONY: build test dist install app release

build:
	go build -ldflags "$(LDFLAGS)" -o daybook .

test:
	go vet ./...
	go test ./...

# One archive per Mac architecture. Each carries the Linux collectors too,
# because the hub is what installs them on remotes. And one per Linux
# architecture, for a machine that is installed by itself: a hub on a server,
# or a collector that joins one.
dist: test
	mkdir -p $(OUT)
	for p in $(PLATFORMS); do \
		GOOS=$${p%-*} GOARCH=$${p#*-} CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(OUT)/daybook-$$p . || exit 1; \
	done
	for a in arm64 amd64; do \
		d=$(OUT)/daybook-macos-$$a && mkdir -p $$d && \
		cp $(OUT)/daybook-darwin-$$a $$d/daybook && \
		cp $(OUT)/daybook-linux-amd64 $(OUT)/daybook-linux-arm64 install.sh $$d/ && \
		tar -C $(OUT) -czf $$d.tar.gz daybook-macos-$$a || exit 1; \
	done
	for a in arm64 amd64; do \
		d=$(OUT)/linux/daybook-linux-$$a && mkdir -p $$d && \
		cp $(OUT)/daybook-linux-$$a $$d/daybook && cp install.sh $$d/ && \
		tar -C $(OUT)/linux -czf $(OUT)/daybook-linux-$$a.tar.gz daybook-linux-$$a || exit 1; \
	done
	ls -lh $(OUT)/*.tar.gz

# Install on this machine from source.
install: dist
	sh $(OUT)/daybook-macos-$(HOST_ARCH)/install.sh

# The menu bar app, for both Mac architectures. It carries the command-line
# tool and the Linux collectors, so opening it once is the whole install.
APP := $(OUT)/Daybook.app
app: dist
	cd menubar && swift build -c release --arch arm64 --arch x86_64
	mkdir -p $(APP)/Contents/MacOS $(APP)/Contents/Resources
	cp menubar/.build/apple/Products/Release/DaybookBar $(APP)/Contents/MacOS/Daybook
	cp menubar/Info.plist $(APP)/Contents/Info.plist
	cp menubar/AppIcon.icns $(APP)/Contents/Resources/AppIcon.icns
	plutil -replace CFBundleShortVersionString -string "$(VERSION)" $(APP)/Contents/Info.plist
	lipo -create -output $(APP)/Contents/Resources/daybook $(OUT)/daybook-darwin-arm64 $(OUT)/daybook-darwin-amd64
	cp $(OUT)/daybook-linux-amd64 $(OUT)/daybook-linux-arm64 $(APP)/Contents/Resources/
	codesign --force --deep --sign - $(APP)
	@echo "Built $(APP)"

# The files a release publishes, named the way the updater looks for them.
release: app
	ditto -c -k --keepParent $(APP) $(OUT)/Daybook-$(VERSION)-macOS.zip
	for a in arm64 amd64; do \
		cp $(OUT)/daybook-macos-$$a.tar.gz $(OUT)/daybook-$(VERSION)-macos-$$a.tar.gz || exit 1; \
		cp $(OUT)/daybook-linux-$$a.tar.gz $(OUT)/daybook-$(VERSION)-linux-$$a.tar.gz || exit 1; \
	done
	ls -lh $(OUT)/*$(VERSION)*

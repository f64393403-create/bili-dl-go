.PHONY: build build-gui build-windows test vet fmt lint coverage clean

BINARY := bili-dl
GUI_BINARY := bili-dl-gui
PKG_CONFIG := github.com/f64393403-create/bili-dl-go/internal/config
VERSION ?= $(shell git describe --tags --exact-match 2>/dev/null | sed 's/^v//')
ifneq ($(strip $(VERSION)),)
  LDFLAGS_VER := -X $(PKG_CONFIG).Version=$(VERSION)
endif
LDFLAGS := -s -w $(LDFLAGS_VER)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/bili-dl

build-gui:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(GUI_BINARY) ./cmd/bili-dl-gui

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY).exe ./cmd/bili-dl
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS) -H=windowsgui" -o $(GUI_BINARY).exe ./cmd/bili-dl-gui

test:
	go test -race ./...

coverage:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

vet:
	go vet ./...
	GOOS=windows GOARCH=amd64 go vet ./...
	GOOS=darwin GOARCH=arm64 go vet ./...

fmt:
	gofmt -s -w bilidl cmd internal

lint: vet
	test -z "$$(gofmt -s -l bilidl cmd internal)"

clean:
	rm -f $(BINARY) $(BINARY).exe $(GUI_BINARY) $(GUI_BINARY).exe coverage.out

.PHONY: build build-gui build-windows test vet fmt lint coverage clean

BINARY := bili-dl
GUI_BINARY := bili-dl-gui

build:
	go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/bili-dl

build-gui:
	go build -trimpath -ldflags="-s -w" -o $(GUI_BINARY) ./cmd/bili-dl-gui

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o $(BINARY).exe ./cmd/bili-dl
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w -H=windowsgui" -o $(GUI_BINARY).exe ./cmd/bili-dl-gui

test:
	go test -race ./...

coverage:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

vet:
	go vet ./...

fmt:
	gofmt -s -w cmd internal

lint: vet
	test -z "$$(gofmt -s -l cmd internal)"

clean:
	rm -f $(BINARY) $(BINARY).exe $(GUI_BINARY) $(GUI_BINARY).exe coverage.out

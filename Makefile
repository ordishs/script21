BINARY = script21
DOCKER_IMAGE = golang:1.26
MOUNT_FLAGS = -v "$(CURDIR)":/app -v "$(HOME)/go/pkg/mod":/go/pkg/mod -w /app -e CGO_ENABLED=1

.PHONY: all build clean

all: build

build:
	docker run --rm --platform linux/amd64 $(MOUNT_FLAGS) $(DOCKER_IMAGE) go build -o $(BINARY)-linux-amd64 .
	docker run --rm --platform linux/arm64 $(MOUNT_FLAGS) $(DOCKER_IMAGE) go build -o $(BINARY)-linux-arm64 .
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=1 go build -o $(BINARY)-darwin-amd64 .
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 go build -o $(BINARY)-darwin-arm64 .

clean:
	rm -f $(BINARY)-linux-amd64 $(BINARY)-linux-arm64 $(BINARY)-darwin-amd64 $(BINARY)-darwin-arm64

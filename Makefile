.PHONY: build test vet fmt docker release clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/xhttp-node ./cmd/xhttp-node

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w cmd internal

docker:
	docker build --build-arg VERSION=dev -t xhttp-node:dev .

release:
	./scripts/build-release.sh $${VERSION:-dev}

clean:
	rm -rf bin dist

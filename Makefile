VERSION := $(shell sed -n 's/^const version = "\(.*\)"/\1/p' main.go)
GO_VISTA := golang:1.10.8
GO_OLD := golang:1.20.14
GO_NEW := golang:1.27.5
RUN := docker run --rm
SOURCE := -v "$(CURDIR)":/src:ro -w /src -e GOCACHE=/tmp/cache
SOURCE_VISTA := -v "$(CURDIR)":/go/src/replado-connector:ro -w /go/src/replado-connector -e GO111MODULE=off -e GOCACHE=/tmp/cache
OUTPUT := -v "$(CURDIR)/dist":/dist
LDFLAGS := -s -w
UPDATE_KEY ?= $(HOME)/.replado/connector-update-key.pem
FILES := Replado-Connector.exe Replado-Connector-Vista.exe Replado-Connector-macOS.zip replado-connector-linux-amd64.tar.gz replado-connector-linux-arm64.tar.gz

.PHONY: all release committed sign test test-alt windows vista macos linux checksums clean
.NOTPARALLEL:

all: test windows vista macos linux checksums

release: committed
	stand=$$(mktemp -d)/connector && commit=$$(git rev-parse HEAD) \
	&& git clone -q . "$$stand" && git -C "$$stand" checkout -q --detach $$commit \
	&& $(MAKE) -C "$$stand" test-alt all sign COMMIT=$$commit \
	&& mkdir -p dist && cp "$$stand"/dist/* dist/

committed:
	@test -z "$$(git status --porcelain)" || { echo "Abbruch: Ein Release entsteht nur aus einem committeten Stand. Offen sind:"; git status --short; exit 1; }

test:
	go vet ./...
	go test -race ./...

test-alt:
	$(RUN) $(SOURCE_VISTA) $(GO_VISTA) sh -c 'go vet . && go test . && GOOS=windows GOARCH=386 go vet .'
	$(RUN) $(SOURCE) $(GO_OLD) sh -c 'go vet ./... && go test ./... && GOOS=windows GOARCH=386 go vet ./... && GOOS=darwin go vet ./...'
	$(RUN) $(SOURCE) $(GO_NEW) sh -c 'go vet ./... && go test ./... && go build -buildvcs=false -o /tmp/connector . && ! go version -m /tmp/connector | grep DefaultGODEBUG'

dist:
	mkdir -p dist

windows: dist
	$(RUN) $(SOURCE) $(OUTPUT) $(GO_OLD) sh -c 'GOOS=windows GOARCH=386 go build -trimpath -ldflags "-H=windowsgui $(LDFLAGS)" -o /dist/Replado-Connector.exe .'

vista: dist
	$(RUN) $(SOURCE_VISTA) $(OUTPUT) $(GO_VISTA) sh -c 'GOOS=windows GOARCH=386 go build -ldflags "-H=windowsgui $(LDFLAGS)" -o /dist/Replado-Connector-Vista.exe .'

macos: dist
	$(RUN) $(SOURCE) $(OUTPUT) $(GO_OLD) sh -c 'GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o /dist/macos-amd64 . && GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o /dist/macos-arm64 .'
	cd dist && lipo -create -output replado-connector macos-amd64 macos-arm64 && rm macos-amd64 macos-arm64
	cd dist && zip -q -X Replado-Connector-macOS.zip replado-connector && rm replado-connector

linux: dist
	$(RUN) $(SOURCE) $(OUTPUT) $(GO_NEW) sh -c 'for a in amd64 arm64; do CGO_ENABLED=0 GOOS=linux GOARCH=$$a go build -trimpath -ldflags "$(LDFLAGS)" -o /dist/linux-$$a/replado-connector . && ! go version -m /dist/linux-$$a/replado-connector | grep DefaultGODEBUG || exit 1; done'
	cd dist && for a in amd64 arm64; do tar -czf replado-connector-linux-$$a.tar.gz -C linux-$$a replado-connector && rm -r linux-$$a; done

checksums:
	cd dist && shasum -a 256 $(FILES) > SHA256SUMS.txt

sign:
	@test "$$(git rev-parse HEAD)" = "$(COMMIT)" && test -z "$$(git status --porcelain)" || { echo "Abbruch: Signiert wird nur, was make release aus einem Commit gebaut hat."; exit 1; }
	@test "$$(openssl ec -in "$(UPDATE_KEY)" -pubout 2>/dev/null | grep -v -- -----)" = "$$(sed -n '/BEGIN PUBLIC KEY/,/END PUBLIC KEY/p' updater.go | grep -v -- -----)" || { echo "Schlüssel passt nicht zum öffentlichen Schlüssel in updater.go"; exit 1; }
	cd dist && python3 -c 'import hashlib,json,sys; print(json.dumps({"version": sys.argv[1], "files": {n: hashlib.sha256(open(n, "rb").read()).hexdigest() for n in sys.argv[2:]}}, sort_keys=True))' $(VERSION) $(FILES) > update.json
	openssl dgst -sha256 -sign "$(UPDATE_KEY)" -out dist/update.json.sig dist/update.json
	openssl ec -in "$(UPDATE_KEY)" -pubout 2>/dev/null | openssl dgst -sha256 -verify /dev/stdin -signature dist/update.json.sig dist/update.json

clean:
	rm -rf dist

VERSION ?= 0.1.0
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS = -X main.version=$(VERSION) -X main.buildDate=$(BUILD_DATE)
GOFILES = $(shell find . -name '*.go' -not -path './web/node_modules/*' -not -path './temp/*')

.PHONY: build test fuzz clean distclean

# One program per folder under cmd/ (cmd/tas once it exists).
build:
	mkdir -p bin
	for d in cmd/*/; do [ -d "$$d" ] || continue; go build -ldflags "$(LDFLAGS)" -o bin/$$(basename $$d) ./$$d || exit 1; done

test:
	@test -z "$$(gofmt -l $(GOFILES))" || (gofmt -l $(GOFILES); exit 1)
	go vet ./...
	go test -race ./...

fuzz:
	for f in FuzzParse FuzzURI FuzzVia FuzzNameAddr FuzzSessionExpires; do go test -run xxx -fuzz "^$$f$$" -fuzztime 30s ./internal/sip || exit 1; done
	go test -run xxx -fuzz FuzzParse -fuzztime 30s ./internal/sdp
	go test -run xxx -fuzz FuzzMerge -fuzztime 30s ./internal/sdp
	go test -run xxx -fuzz FuzzParse -fuzztime 30s ./internal/multipart
	go test -run xxx -fuzz FuzzSubstitute -fuzztime 30s ./internal/resolve
	go test -run xxx -fuzz FuzzAnswer -fuzztime 30s ./internal/stun
	go test -run xxx -fuzz FuzzSave -fuzztime 30s ./internal/config
	go test -run xxx -fuzz FuzzTranslate -fuzztime 30s ./roles/tas/numbering
	go test -run xxx -fuzz FuzzRetarget -fuzztime 30s ./roles/tas
	go test -run xxx -fuzz FuzzDivertHistory -fuzztime 30s ./roles/tas
	go test -run xxx -fuzz FuzzParseCDIV -fuzztime 30s ./roles/tas/simservs
	go test -run xxx -fuzz FuzzCount -fuzztime 30s ./roles/tas/cdiv

clean:
	rm -rf bin

distclean: clean
	rm -rf web/node_modules

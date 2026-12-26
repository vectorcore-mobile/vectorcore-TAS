VERSION ?= 0.1.0
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS = -X main.version=$(VERSION) -X main.buildDate=$(BUILD_DATE)
GOFILES = $(shell find . -name '*.go' -not -path './web/node_modules/*' -not -path './temp/*')

.PHONY: build web manual test fuzz check clean distclean

# One program per folder under cmd/. The web UIs are embedded from web/dist (TAS)
# and web/voicemail/dist, which are committed: make web rebuilds them (needs Node).
build:
	mkdir -p bin
	for d in cmd/*/; do [ -d "$$d" ] || continue; go build -ldflags "$(LDFLAGS)" -o bin/$$(basename $$d) ./$$d || exit 1; done

# Go types -> OpenAPI -> TypeScript types -> web/dist (committed).
web:
	go run ./cmd/tas -openapi > web/openapi.json
	go run ./cmd/voicemail -openapi > web/voicemail/openapi.json
	cd web && npm ci --no-fund --no-audit && npm run types && npm test && npm run build

# The operator manual (committed). Needs Python with reportlab and the DejaVu fonts.
PYTHON ?= python3
manual:
	$(PYTHON) docs/manual/build.py . docs/manual/VectorCore-TAS-Manual.pdf

test:
	@test -z "$$(gofmt -l $(GOFILES))" || (gofmt -l $(GOFILES); exit 1)
	go vet ./...
	go test -race ./...

fuzz:
	for f in FuzzParse FuzzURI FuzzVia FuzzNameAddr FuzzSessionExpires; do go test -run xxx -fuzz "^$$f$$" -fuzztime 30s ./internal/sip || exit 1; done
	go test -run xxx -fuzz FuzzParse -fuzztime 30s ./internal/sdp
	go test -run xxx -fuzz FuzzMerge -fuzztime 30s ./internal/sdp
	go test -run xxx -fuzz FuzzParse -fuzztime 30s ./internal/multipart
	go test -run xxx -fuzz FuzzParseRTP -fuzztime 30s ./internal/mixer
	go test -run xxx -fuzz FuzzSenderReport -fuzztime 30s ./internal/mixer
	go test -run xxx -fuzz FuzzParseWAV -fuzztime 30s ./internal/mixer
	go test -run xxx -fuzz FuzzKeys -fuzztime 30s ./internal/mixer
	go test -run xxx -fuzz FuzzSubstitute -fuzztime 30s ./internal/resolve
	go test -run xxx -fuzz FuzzAnswer -fuzztime 30s ./internal/stun
	go test -run xxx -fuzz FuzzSave -fuzztime 30s ./internal/config
	go test -run xxx -fuzz FuzzReadAnswer -fuzztime 30s ./internal/ro
	go test -run xxx -fuzz FuzzBalance -fuzztime 30s ./internal/ro
	go test -run xxx -fuzz FuzzParse -fuzztime 30s ./internal/digest
	go test -run xxx -fuzz FuzzReadPDU -fuzztime 30s ./internal/smpp
	go test -run xxx -fuzz FuzzReadBIA -fuzztime 30s ./internal/zn
	go test -run xxx -fuzz FuzzLogin -fuzztime 30s ./roles/tas/ut
	go test -run xxx -fuzz FuzzTranslate -fuzztime 30s ./roles/tas/numbering
	go test -run xxx -fuzz FuzzRead -fuzztime 30s ./roles/tas/ussd
	go test -run xxx -fuzz FuzzRetarget -fuzztime 30s ./roles/tas
	go test -run xxx -fuzz FuzzDivertHistory -fuzztime 30s ./roles/tas
	go test -run xxx -fuzz FuzzInternational -fuzztime 30s ./roles/tas
	go test -run xxx -fuzz FuzzParseCDIV -fuzztime 30s ./roles/tas/simservs
	go test -run xxx -fuzz FuzzAnswer -fuzztime 30s ./roles/tas/conference
	go test -run xxx -fuzz FuzzReferTo -fuzztime 30s ./roles/tas/conference
	go test -run xxx -fuzz FuzzCount -fuzztime 30s ./roles/tas/cdiv
	go test -run xxx -fuzz FuzzForwarded -fuzztime 30s ./roles/voicemail

# For CI: fails if the committed UI does not match its source.
check: web test
	git diff --exit-code -- web/dist web/openapi.json web/src/api.gen.ts web/voicemail
	test -z "$$(git ls-files --others --exclude-standard web/dist web/voicemail)"

# Built programs only. The generated UI (web/dist, openapi.json, api.gen.ts) is
# committed and stays.
clean:
	rm -rf bin

# Also the UI's downloaded packages; make web installs them again.
distclean: clean
	rm -rf web/node_modules

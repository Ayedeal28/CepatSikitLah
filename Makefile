# make        -> builds CepatSikitLah.exe (the desktop app)
# make cli    -> builds csl.exe (command-line version)
# make test   -> runs all tests
# make icons  -> redraws the icons (build/icongen) and embeds them in the .exe (build/winres)

# Pure Go build: no C compiler needed.
export CGO_ENABLED = 0
VERSION ?= dev

.PHONY: app cli test icons

app:
	go build -tags desktop,production -ldflags "-H windowsgui -s -w -X main.version=$(VERSION)" -o CepatSikitLah.exe .

cli:
	go build -ldflags "-s -w" -o csl.exe ./cmd/csl

test:
	go test ./...

icons:
	go run ./build/icongen
	go run ./build/winres

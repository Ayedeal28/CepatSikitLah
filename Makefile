# make        -> builds CepatSikitLah.exe (the desktop app)
# make cli    -> builds csl.exe (command-line version)
# make test   -> runs all tests

# Pure Go build: no C compiler needed.
export CGO_ENABLED = 0

.PHONY: app cli test

app:
	go build -tags desktop,production -ldflags "-H windowsgui -s -w" -o CepatSikitLah.exe .

cli:
	go build -ldflags "-s -w" -o csl.exe ./cmd/csl

test:
	go test ./...

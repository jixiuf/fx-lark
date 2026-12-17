.PHONY: build test live-test run

build:
	go build -o fx-lark .

test:
	go vet ./...
	go test ./...

live-test:
	FX_LARK_LIVE_TEST=1 go test ./internal/fxsession -run TestLivePrompt -v

run: build
	./fx-lark

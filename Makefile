.PHONY: build test live-test run install restart

build:
	go build -o fx-lark .
install:build
	cp -f fx-lark /usr/local/bin/
restart:install
	systemctl --user restart fx-lark

test:
	go vet ./...
	go test ./...

live-test:
	FX_LARK_LIVE_TEST=1 go test ./internal/fxsession -run TestLivePrompt -v

run: build
	./fx-lark

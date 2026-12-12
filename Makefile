GO ?= /usr/local/go/bin/go
ifeq (,$(wildcard $(GO)))
GO := go
endif

.PHONY: build test vet sync-cn sync-us screen-cn screen-us screen-all sensitivity backtest run-server clean

build:
	$(GO) build -o bin/sync ./cmd/sync
	$(GO) build -o bin/screen ./cmd/screen
	$(GO) build -o bin/sensitivity ./cmd/sensitivity
	$(GO) build -o bin/backtest ./cmd/backtest
	$(GO) build -o bin/finance-server ./cmd/server

sync-cn:
	$(GO) run ./cmd/sync -market cn -years 2016..2025 -out ./data

sync-us:
	$(GO) run ./cmd/sync -market us -years 2016..2025 -out ./data

screen-cn:
	$(GO) run ./cmd/screen -market cn -config-dir ./configs -data-dir ./data

screen-us:
	$(GO) run ./cmd/screen -market us -config-dir ./configs -data-dir ./data

screen-all:
	$(GO) run ./cmd/screen -market all -config-dir ./configs -data-dir ./data

sensitivity:
	$(GO) run ./cmd/sensitivity -market all -delta 0.20 -trials 300 -config-dir ./configs -data-dir ./data

backtest:
	$(GO) run ./cmd/backtest -market all -config-dir ./configs -data-dir ./data

test:
	$(GO) test -v -race ./...

vet:
	$(GO) vet ./...

run-server:
	$(GO) run ./cmd/server

clean:
	rm -rf bin/

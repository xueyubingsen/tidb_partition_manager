.PHONY: build build-linux build-linux-aarch64 build-converter build-converter-linux build-converter-linux-aarch64 test test-corpus fmt

build:
	mkdir -p bin
	go build -trimpath -o bin/tidb-partition-manager ./cmd/tidb-partition-manager

build-linux:
	mkdir -p bin
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o bin/tidb-partition-manager-linux-amd64 ./cmd/tidb-partition-manager

build-linux-aarch64:
	mkdir -p bin
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o bin/tidb-partition-manager-linux-aarch64 ./cmd/tidb-partition-manager

build-converter:
	mkdir -p bin
	go build -trimpath -o bin/sdb-policy-converter ./cmd/sdb-policy-converter

build-converter-linux:
	mkdir -p bin
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o bin/sdb-policy-converter-linux-amd64 ./cmd/sdb-policy-converter

build-converter-linux-aarch64:
	mkdir -p bin
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o bin/sdb-policy-converter-linux-aarch64 ./cmd/sdb-policy-converter

test:
	go test ./...

test-corpus:
	TPM_COLLECTION_DIR="$${TPM_COLLECTION_DIR:-$$HOME/Downloads/tidb_partition_manager/collection}" \
	TPM_TABLE_DDL_DIR="$${TPM_TABLE_DDL_DIR:-$$HOME/Downloads/tidb_partition_manager/table_ddl}" \
	go test -v ./internal/converter ./internal/app

fmt:
	gofmt -w cmd internal

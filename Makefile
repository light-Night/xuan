.PHONY: build web test

build: web
	go build -tags web -trimpath -o bin/xuand ./cmd/xuand

web:
	npm --prefix apps/web ci
	npm --prefix apps/web run build

test:
	go test ./...
	npm --prefix apps/web ci
	npm --prefix apps/web test

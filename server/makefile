update-linter:
	brew upgrade golangci-lint

lint:
	golangci-lint run -v

test-coverage-number:
	go test -v -coverprofile=profile.cov ./...
	go tool cover -func profile.cov
	rm profile.cov

test-coverage-html:
	go test -v -coverprofile=profile.cov ./...
	go tool cover -html profile.cov
	rm profile.cov

test:
	go test -race -count=1 ./...

deploy-check: test lint

migration-create-file:
	goose -dir migrations/pgsql create init sql

migration-up:
	goose -dir migrations/pgsql up

migration-down:
	goose -dir migrations/pgsql down

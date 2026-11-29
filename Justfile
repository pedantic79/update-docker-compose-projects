EXE:="update-docker-compose-projects"

# Build and deploy the binary to every host in .mapping.json
[group('deploy')]
build-all: #!/usr/bin/env bash
    for i in $(jq -r 'to_entries|.[].key' .mapping.json); do just build $i; done

# Copy the built binary to ~/bin on a host
[group('deploy')]
copy hostname:
    scp {{EXE}} {{hostname}}:~/bin

# Build and deploy the binary to a host, using its architecture from .mapping.json
[group('deploy')]
build hostname:
    just build-with-arch "{{hostname}}" $(jq -r --arg name "{{hostname}}" '.[$name]' .mapping.json)

# Build a Linux binary for an architecture, deploy it to a host, and clean up
[group('deploy')]
build-with-arch hostname arch: (_build-arch arch) (copy hostname) clean

# Build a static Linux binary for an architecture
_build-arch arch:
    CGO_ENABLED=0 GOOS=linux GOARCH={{arch}} go build -o {{EXE}} .

# Remove the built binary
[group('deploy')]
clean:
    rm -f {{EXE}}

# Format all Go source files with gofmt
[group('dev')]
fmt:
    find . \( -path ./.git -o -path ./vendor \) -prune -o -type f -name '*.go' -exec gofmt -w {} +

# Fail if any Go source file is not gofmt-formatted
[group('dev')]
fmt-check:
    #!/usr/bin/env bash
    set -euo pipefail
    unformatted="$(find . \( -path ./.git -o -path ./vendor \) -prune -o -type f -name '*.go' -exec gofmt -l {} +)"
    if [[ -n "$unformatted" ]]; then
        echo "Go files need formatting:"
        echo "$unformatted"
        exit 1
    fi

# Run golangci-lint on all packages
[group('dev')]
lint:
    golangci-lint run ./...

# Run the test suite with the race detector
[group('dev')]
test:
    go test -race ./...

# Run tests and print per-function statement coverage
[group('dev')]
coverage:
    go test -covermode=atomic -coverprofile=coverage.out ./...
    go tool cover -func=coverage.out

# Check formatting, lint, and run race-enabled tests
[group('dev')]
check: fmt-check lint test

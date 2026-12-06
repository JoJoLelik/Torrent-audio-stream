#!/bin/sh
# audit: the checks beyond `make lint test`, each in its own container, so a
# machine with Docker and nothing else runs them all. Findings do not stop the
# run: every step writes its report to $REPORTS/<step>.txt, and summary.txt
# lists each step's exit code and time. Run from the repository root.
set -u

GO_IMAGE=${GO_IMAGE:-golang:1.27}
LINT_IMAGE=${LINT_IMAGE:-golangci/golangci-lint:v2.15.0}
TRIVY_IMAGE=${TRIVY_IMAGE:-aquasec/trivy:0.77.0}
GOVULNCHECK=${GOVULNCHECK:-golang.org/x/vuln/cmd/govulncheck@v1.10.0}
DEADCODE=${DEADCODE:-golang.org/x/tools/cmd/deadcode@v0.53.0}
# The race detector multiplies memory; one package at a time fits a small machine.
TEST_FLAGS=${TEST_FLAGS:--p 1}
OUT=${REPORTS:-reports}

src=$(pwd)
mkdir -p "$OUT"
summary="$OUT/summary.txt"
: >"$summary"

# The module and build caches live in named volumes, so a second run does not
# download and compile everything again.
in_go() {
	docker run --rm -v "$src":/src -w /src \
		-v tas-gomod:/go/pkg/mod -v tas-gocache:/root/.cache/go-build "$@"
}

step() {
	name=$1
	shift
	echo "== $name"
	start=$(date +%s)
	"$@" >"$OUT/$name.txt" 2>&1
	code=$?
	printf '%-10s exit %-3d %5ss\n' "$name" "$code" "$(($(date +%s) - start))" | tee -a "$summary"
}

step format in_go "$GO_IMAGE" sh -c 'out=$(gofmt -l $(go list -f "{{.Dir}}" ./...)); echo "$out"; test -z "$out"'
step vet in_go "$GO_IMAGE" go vet ./...
step modules in_go "$GO_IMAGE" sh -c 'go mod verify && go mod tidy -diff'
step test in_go -e CGO_ENABLED=1 "$GO_IMAGE" sh -c \
	"go test -race -shuffle=on -count=1 $TEST_FLAGS -covermode=atomic -coverprofile=$OUT/cover.out ./..."
step coverage in_go "$GO_IMAGE" go tool cover -func="$OUT/cover.out"
step lint in_go -e GOGC=50 -v tas-lintcache:/root/.cache/golangci-lint "$LINT_IMAGE" golangci-lint run ./...
step vuln in_go "$GO_IMAGE" go run "$GOVULNCHECK" ./...
step deadcode in_go "$GO_IMAGE" go run "$DEADCODE" -test ./...
step trivy docker run --rm -v "$src":/src -v tas-trivy:/root/.cache "$TRIVY_IMAGE" \
	fs --scanners vuln,secret,misconfig --skip-dirs /src/dist --skip-dirs /src/"$OUT" /src

echo
echo "reports: $OUT/"
cat "$summary"

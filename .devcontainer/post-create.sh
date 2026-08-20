#!/usr/bin/env bash
set -euo pipefail

echo "📦 Downloading Go module dependencies..."
go mod download

echo "🔍 Installing golangci-lint..."
if ! command -v golangci-lint &>/dev/null; then
  curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/master/install.sh | sh -s -- -b "$(go env GOPATH)/bin"
fi

echo "🛠️  Building runfromyaml binary..."
go build -o runfromyaml .

echo "✅ Devcontainer ready. Run ./runfromyaml --help to get started."

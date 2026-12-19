#!/usr/bin/env bash
set -euo pipefail
# 使用随机本机端口和容器内临时数据，验证真实的内嵌页面和登录后版本接口。
container=$(docker run -d -p 127.0.0.1::8080 -e TGX_SETUP_KEY=ci-local "$1")
cookies=$(mktemp)
trap 'docker rm -f "$container" >/dev/null; rm -f "$cookies"' EXIT
url=http://$(docker port "$container" 8080/tcp)
curl -fsS --retry 10 --retry-all-errors --retry-delay 1 "$url/" | grep -q 'id="root"'
curl -fsS -c "$cookies" -H 'X-TGX: 1' -H 'Content-Type: application/json' \
  -d '{"key":"ci-local","password":"ci-local-only"}' "$url/api/v1/auth/login"
curl -fsS -b "$cookies" "$url/api/v1/version" | jq -e --arg version "$2" '.current == $version'

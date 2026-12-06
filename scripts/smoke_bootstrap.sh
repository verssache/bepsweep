#!/usr/bin/env bash
# Boots the HTTP API alone against a disposable database and exercises the
# invoice contract end to end. Fails loudly on any non-2xx.
set -euo pipefail

: "${TEST_DATABASE_URL:?set TEST_DATABASE_URL}"
: "${PORT:=18080}"

export DATABASE_URL="$TEST_DATABASE_URL"
export API_LISTEN_ADDR=":$PORT"
export API_BOOTSTRAP_KEY="smoke-bootstrap"
export BSC_NODE_HTTP_URL="${BSC_NODE_HTTP_URL:-https://bsc-dataseed.binance.org}"
export BSC_NODE_WSS_URL=""
export BSC_USDT_CONTRACT="0x55d398326f99059ff775485246999027b3197955"
export BSC_CHAIN_ID="56"
export CREATE2_FACTORY_ADDRESS="0x1234567890abcdef1234567890abcdef12345678"
export CREATE2_INIT_CODE_HASH="0x342f960a96dd4ed0254031f1d62921aac9bc96ffd05100d19cc140fac002d58a"
export CREATE2_COLLECTOR_ADDRESS="0x0000000000000000000000000000000000000001"
export CREATE2_OPERATOR_ADDRESS="0x8fd379246834eac74b8419ffda202cf8051f7a03"
export CREATE2_OPERATOR_PRIVATE_KEY="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
export CREATE2_DERIVATION_VERSION="create2-v1"
export SWEEP_ENABLED="false"

go build -o /tmp/bepsweep ./cmd/bepsweep
/tmp/bepsweep >/tmp/bepsweep-smoke.log 2>&1 &
PID=$!
trap 'kill $PID 2>/dev/null || true' EXIT

for _ in $(seq 1 30); do
  if curl -sf "http://127.0.0.1:$PORT/healthz" >/dev/null; then break; fi
  sleep 0.5
done

KEY=$(curl -sfX POST "http://127.0.0.1:$PORT/v1/api-keys" \
  -H "Authorization: Bearer $API_BOOTSTRAP_KEY" -d '{"name":"smoke"}' | sed -E 's/.*"api_key":"([^"]+)".*/\1/')
test -n "$KEY"

# Unique per run so a second run against the same database is not a 409.
EXTERNAL_ID="smoke-$RANDOM-$$"
curl -sfX POST "http://127.0.0.1:$PORT/v1/invoices" \
  -H "Authorization: Bearer $KEY" \
  -d "{\"amount\":\"12.5\",\"external_id\":\"$EXTERNAL_ID\"}" \
  | grep -q '"amount_wei":"12500000000000000000"'

curl -sf "http://127.0.0.1:$PORT/metrics" | grep -q bepsweep_blocks_processed_total
echo "smoke ok"

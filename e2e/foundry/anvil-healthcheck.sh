#!/usr/bin/env bash
set -eu

# The upstream ARM64 image includes Bash but lacks a working Cast binary.
request='{"jsonrpc":"2.0","method":"eth_blockNumber","params":[],"id":1}'
exec 3<>/dev/tcp/127.0.0.1/8545
printf 'POST / HTTP/1.0\r\nContent-Type: application/json\r\nContent-Length: %s\r\n\r\n%s' "${#request}" "$request" >&3
grep -Eq '"result":"0x[0-9a-f]+"' <&3

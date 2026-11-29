#!/bin/sh
# Fails when a Rust transport bridge binary links the host's OpenSSL
# (libssl / libcrypto): the gateway image the core runs in has none, so the
# bridges link their TLS statically (CONTRACTS §143.1).
set -eu
for bin in "$@"; do
  if ! deps=$(ldd "$bin" 2>&1); then
    case $deps in
    *"not a dynamic executable"*) echo "$bin: static executable"; continue ;;
    esac
    echo "$deps" >&2
    exit 1
  fi
  if echo "$deps" | grep -Eq 'libssl|libcrypto'; then
    echo "::error::$bin links the host OpenSSL:" >&2
    echo "$deps" >&2
    exit 1
  fi
  echo "$bin: no dynamic libssl/libcrypto"
  echo "$deps"
done

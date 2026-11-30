#!/bin/sh
# Fails when a Rust transport bridge binary links the host's OpenSSL
# (libssl / libcrypto): the runtime and gateway images have none, so the
# bridges link their TLS statically (native-tls-vendored / rustls).
set -eu
if [ "$#" -lt 1 ]; then
  echo "usage: $0 <binary>..." >&2
  exit 2
fi
for bin in "$@"; do
  if [ ! -f "$bin" ]; then
    echo "::error::missing binary: $bin" >&2
    exit 1
  fi
  if command -v readelf >/dev/null 2>&1; then
    deps=$(readelf -d "$bin")
    needed=$(printf '%s\n' "$deps" | grep '(NEEDED)' || true)
    if printf '%s\n' "$needed" | grep -Eq 'libssl|libcrypto'; then
      echo "::error::$bin links the host OpenSSL:" >&2
      printf '%s\n' "$needed" >&2
      exit 1
    fi
    if [ -z "$needed" ]; then
      echo "$bin: static executable"
    else
      echo "$bin: no dynamic libssl/libcrypto"
      printf '%s\n' "$needed"
    fi
    continue
  fi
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

#!/usr/bin/env bash
# Create the self-signed code-signing certificate for the Windows client (SFW),
# once. Needs only openssl. Optional: without it every build signs with a new
# throwaway certificate. With it every release has the same signer, which the
# client's daemon compares with the app's.
# Writes three files to a directory outside the repository and prints what to
# put into the repository secrets.
#
# usage: scripts/make-windows-cert.sh [OUT_DIR]     (default: ~/sing-box-ut-windows-cert)
set -euo pipefail
out=${1:-$HOME/sing-box-ut-windows-cert}
[ ! -e "$out/windows-signing.p12" ] || { echo "make-windows-cert: $out/windows-signing.p12 already exists, not overwriting" >&2; exit 1; }
umask 077
mkdir -p "$out"
pass=$(openssl rand -hex 16)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# The daemon accepts an untrusted signer only if it is self-signed, currently
# valid and marked for code signing.
openssl req -x509 -newkey rsa:3072 -sha256 -nodes -keyout "$tmp/key.pem" -out "$tmp/cert.pem" \
  -days 10950 -subj "/CN=sing-box-ut" \
  -addext "keyUsage=critical,digitalSignature" -addext "extendedKeyUsage=codeSigning" 2>/dev/null
# 3DES/SHA1 PKCS#12: what signtool reads on every Windows version.
openssl pkcs12 -export -inkey "$tmp/key.pem" -in "$tmp/cert.pem" -name sing-box-ut \
  -keypbe PBE-SHA1-3DES -certpbe PBE-SHA1-3DES -macalg sha1 \
  -out "$out/windows-signing.p12" -passout "pass:$pass"
base64 -w0 "$out/windows-signing.p12" > "$out/WINDOWS_SIGNING_P12_BASE64.txt"
printf '%s' "$pass" > "$out/WINDOWS_SIGNING_P12_PASS.txt"
cat <<DONE
Certificate written to $out

Repository secrets (Settings -> Secrets and variables -> Actions -> New repository secret):
  WINDOWS_SIGNING_P12_BASE64   contents of $out/WINDOWS_SIGNING_P12_BASE64.txt
  WINDOWS_SIGNING_P12_PASS     contents of $out/WINDOWS_SIGNING_P12_PASS.txt
DONE

#!/usr/bin/env bash
# Creates a throwaway CA and serving certificate for Plimsoll's webhook,
# stores them in the plimsoll-webhook-tls secret, and sets the webhook's
# caBundle. For local clusters; use cert-manager elsewhere.
set -euo pipefail
ctx=${1:?usage: webhook-certs.sh <kube-context>}
svc=plimsoll.plimsoll-system.svc
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cat > "$dir/ext.cnf" <<CNF
[req]
distinguished_name = dn
[dn]
[ext]
subjectAltName = DNS:$svc,DNS:$svc.cluster.local
extendedKeyUsage = serverAuth
CNF
openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=plimsoll-ca" \
  -keyout "$dir/ca.key" -out "$dir/ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=$svc" -config "$dir/ext.cnf" \
  -keyout "$dir/tls.key" -out "$dir/tls.csr" 2>/dev/null
openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -CAcreateserial \
  -days 30 -extfile "$dir/ext.cnf" -extensions ext -out "$dir/tls.crt" 2>/dev/null
kubectl --context "$ctx" -n plimsoll-system create secret tls plimsoll-webhook-tls \
  --cert "$dir/tls.crt" --key "$dir/tls.key" --dry-run=client -o yaml | kubectl --context "$ctx" apply -f -
ca=$(base64 < "$dir/ca.crt" | tr -d '\n')
kubectl --context "$ctx" patch validatingwebhookconfiguration plimsoll --type=json \
  -p "[{\"op\":\"replace\",\"path\":\"/webhooks/0/clientConfig/caBundle\",\"value\":\"$ca\"}]"

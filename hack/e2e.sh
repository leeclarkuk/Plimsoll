#!/usr/bin/env bash
# Checks Plimsoll running in a cluster: run after `make deploy`. Applies the
# demo with kubectl, then checks that triage-safe is admitted and within its
# intent, and that triage is refused with its path to cluster-admin.
set -euo pipefail
ctx=${1:?usage: e2e.sh <kube-context>}
k() { kubectl --context "$ctx" "$@"; }
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

k apply -f examples/demo/platform/
k apply -f examples/demo/triage-safe/10-mcp-k8s-readonly.yaml -f examples/demo/triage/20-mcp-kubectl.yaml

# The rollout can finish before the Service routes to the new pod: wait
# until the webhook answers a dry run.
for i in $(seq 30); do
  k apply --dry-run=server -f examples/demo/triage-safe/30-agent-triage-safe.yaml > /dev/null 2>&1 && break
  test "$i" = 30 && { echo "Plimsoll's webhook doesn't answer"; exit 1; }
  sleep 2
done

k apply -f examples/demo/triage-safe/30-agent-triage-safe.yaml
k -n payments wait agent/triage-safe --for=jsonpath='{.status.conditions[0].status}'=True --timeout=120s

if k apply -f examples/demo/triage/30-agent-triage.yaml 2> "$dir/triage.err"; then
  echo "triage was admitted"
  exit 1
fi
cat "$dir/triage.err"
grep -q 'denied the request' "$dir/triage.err"
grep -q 'ClusterRole/cluster-admin' "$dir/triage.err"
k get agents -A
echo "e2e: ok"

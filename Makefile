export PATH := $(HOME)/.local/go/bin:$(PATH)
CLUSTER ?= plimsoll
# provider-aws release whose CRDs the demo's AWS objects are checked against.
PROVIDER_AWS ?= v2.10.0
PROVIDER_CRDS := iam.aws.upbound.io_roles iam.aws.upbound.io_policies \
	iam.aws.upbound.io_rolepolicyattachments iam.aws.upbound.io_rolepolicies \
	iam.aws.m.upbound.io_roles eks.aws.upbound.io_podidentityassociations \
	eks.aws.m.upbound.io_podidentityassociations s3.aws.upbound.io_buckets

.PHONY: build test lint demo kind-up kind-validate kind-down

build:
	go build -o bin/plimsoll ./cmd/plimsoll

test:
	go test ./...

lint:
	golangci-lint run ./...

# Exits 2: triage-safe is within its intent, triage is not.
demo: build
	./bin/plimsoll check -f examples/demo

kind-up:
	kind get clusters | grep -qx $(CLUSTER) || kind create cluster --name $(CLUSTER) --wait 120s

.cache/crds-$(PROVIDER_AWS):
	mkdir -p $@
	for c in $(PROVIDER_CRDS); do curl -fsSL -o $@/$$c.yaml \
		https://raw.githubusercontent.com/crossplane-contrib/provider-upjet-aws/$(PROVIDER_AWS)/package/crds/$$c.yaml || exit 1; done

# Loads Plimsoll's CRDs and provider-aws's into a real API server, then
# server-side dry-runs the demo. Unknown fields fail (strict validation), so
# this also checks the provider field names Plimsoll reads.
kind-validate: kind-up .cache/crds-$(PROVIDER_AWS)
	kubectl --context kind-$(CLUSTER) apply -f config/crd/
	kubectl --context kind-$(CLUSTER) apply --server-side -f .cache/crds-$(PROVIDER_AWS)/
	kubectl --context kind-$(CLUSTER) wait --for condition=established crd --all --timeout=60s
	kubectl --context kind-$(CLUSTER) apply -f examples/demo/00-namespaces.yaml
	kubectl --context kind-$(CLUSTER) apply --dry-run=server -f examples/demo/

kind-down:
	kind delete cluster --name $(CLUSTER)

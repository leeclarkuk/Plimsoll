export PATH := $(HOME)/.local/go/bin:$(PATH)
CLUSTER ?= plimsoll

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

# Loads the CRDs and the demo into a real API server to validate the schemas.
kind-validate: kind-up
	kubectl --context kind-$(CLUSTER) apply -f config/crd/
	kubectl --context kind-$(CLUSTER) wait --for condition=established crd/agents.plimsoll.dev crd/mcpservers.plimsoll.dev --timeout=60s
	# The AWS objects need Crossplane's provider CRDs, so they are left out here.
	for f in examples/demo/*.yaml; do case $$f in *aws*) ;; *) kubectl --context kind-$(CLUSTER) apply --dry-run=server -f $$f || exit 1;; esac; done

kind-down:
	kind delete cluster --name $(CLUSTER)

# go from PATH, or the toolchain in ~/.local/go.
GO ?= $(shell command -v go 2>/dev/null || echo $(HOME)/.local/go/bin/go)
CLUSTER ?= plimsoll
# provider-aws release whose CRDs the demo's AWS objects are checked against.
PROVIDER_AWS ?= v2.10.0
PROVIDER_CRDS := iam.aws.upbound.io_roles iam.aws.upbound.io_policies \
	iam.aws.upbound.io_rolepolicyattachments iam.aws.upbound.io_rolepolicies \
	iam.aws.m.upbound.io_roles eks.aws.upbound.io_podidentityassociations \
	eks.aws.m.upbound.io_podidentityassociations s3.aws.upbound.io_buckets

.PHONY: build test lint demo kind-up kind-validate kind-down image deploy e2e argocd-demo

build:
	$(GO) build -o bin/plimsoll ./cmd/plimsoll

test:
	$(GO) test ./...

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
	kubectl --context kind-$(CLUSTER) apply -f examples/demo/platform/00-namespaces.yaml
	kubectl --context kind-$(CLUSTER) apply --dry-run=server -R -f examples/demo/

kind-down:
	kind delete cluster --name $(CLUSTER)

ARCH ?= $(shell $(GO) env GOARCH)
ARGOCD ?= v3.6.6

# Linux binaries for the images, built outside Docker (see Dockerfile).
image:
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 $(GO) build -trimpath -o bin/linux-$(ARCH)/plimsoll ./cmd/plimsoll
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 $(GO) build -trimpath -o bin/linux-$(ARCH)/gitserver ./hack/gitserver
	docker build --build-arg TARGETARCH=$(ARCH) -t plimsoll:dev .
	docker build --build-arg TARGETARCH=$(ARCH) -t plimsoll-gitserver:dev -f hack/gitserver/Dockerfile .

# Plimsoll's controller and webhook in the kind cluster.
deploy: kind-validate image
	kind load docker-image plimsoll:dev --name $(CLUSTER)
	kubectl --context kind-$(CLUSTER) apply -f deploy/plimsoll.yaml
	hack/webhook-certs.sh kind-$(CLUSTER)
	kubectl --context kind-$(CLUSTER) -n plimsoll-system rollout restart deployment/plimsoll
	kubectl --context kind-$(CLUSTER) -n plimsoll-system rollout status deployment/plimsoll --timeout=120s

# Applies the demo with kubectl against Plimsoll's webhook, as CI does:
# triage-safe is admitted, and triage is refused.
e2e: deploy
	hack/e2e.sh kind-$(CLUSTER)

# The full demo: Argo CD syncs both agents from an in-cluster git server.
argocd-demo: deploy
	kind load docker-image plimsoll-gitserver:dev --name $(CLUSTER)
	kubectl --context kind-$(CLUSTER) apply -f examples/argocd/gitserver.yaml
	kubectl --context kind-$(CLUSTER) -n gitserver rollout restart deployment/gitserver
	kubectl --context kind-$(CLUSTER) create namespace argocd --dry-run=client -o yaml | kubectl --context kind-$(CLUSTER) apply -f -
	kubectl --context kind-$(CLUSTER) -n argocd apply --server-side --force-conflicts \
		-f https://raw.githubusercontent.com/argoproj/argo-cd/$(ARGOCD)/manifests/install.yaml
	kubectl --context kind-$(CLUSTER) -n argocd patch configmap argocd-cm --type merge --patch-file deploy/argocd-health.yaml
	kubectl --context kind-$(CLUSTER) -n argocd patch configmap argocd-cm --type merge --patch-file examples/argocd/argocd-cm-demo.yaml
	# Argo CD 3 no longer stores per-resource health in the Application; keep it, so an Agent's message shows.
	kubectl --context kind-$(CLUSTER) -n argocd patch configmap argocd-cmd-params-cm --type merge -p '{"data":{"controller.resource.health.persist":"true"}}'
	kubectl --context kind-$(CLUSTER) -n argocd rollout restart deployment/argocd-repo-server statefulset/argocd-application-controller
	kubectl --context kind-$(CLUSTER) -n argocd rollout status statefulset/argocd-application-controller --timeout=300s
	kubectl --context kind-$(CLUSTER) -n argocd rollout status deployment/argocd-repo-server --timeout=300s
	kubectl --context kind-$(CLUSTER) -n gitserver rollout status deployment/gitserver --timeout=120s
	kubectl --context kind-$(CLUSTER) apply -f examples/argocd/apps.yaml
	@echo "Argo CD UI: kubectl --context kind-$(CLUSTER) -n argocd port-forward svc/argocd-server 8080:443"
	@echo "admin password: kubectl --context kind-$(CLUSTER) -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d"

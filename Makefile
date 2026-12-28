# Image URL to use all building/pushing image targets
IMG ?= controller:latest

# BUILD_LDFLAGS for the manager binary. Note: the Go 1.27 darwin/arm64 linker
# has a known bug ("combining dwarf failed: no room to add dwarf info")
# that is worked around by stripping DWARF with -w. Override with
# BUILD_LDFLAGS="" once the toolchain is fixed.
BUILD_LDFLAGS ?= -w

# Name embedded in crust-gather archive tags for failed e2e runs.
RUN_NAME ?= capi-e2e

# Lima's Go packages stamp instances with pkg/version.Version, which is only
# filled in at link time. Without this the limactl-agent creates instances whose
# lima-version file is "<unknown>" (limactl then warns on every command), so
# embed the lima module version the agent is built against.
LIMA_MODULE_VERSION := $(shell go list -m -f '{{.Version}}' github.com/lima-vm/lima/v2)
# Provider version stamped into the agent (doubles as the manifest bundle OCI
# tag in the scaffolded CR): tagged dev builds carry the real tag, untagged
# trees fall back to latest, the moving bundle tag.
AGENT_VERSION ?= $(shell git describe --tags --abbrev=0 2>/dev/null || echo latest)
AGENT_LDFLAGS ?= $(BUILD_LDFLAGS) -X main.version=$(AGENT_VERSION) -X github.com/lima-vm/lima/v2/pkg/version.Version=$(LIMA_MODULE_VERSION)

# Setting SHELL to bash allows bash commands to be executed via recipes.
SHELL := /usr/bin/env bash -o nounset -o pipefail -c

# Directories.
BIN_DIR := $(abspath bin)
TOOLS := $(abspath tools)
TOOLS_BIN_DIR := $(TOOLS)/bin

# Tool versions, pinned to latest releases.
SETUP_ENVTEST_VER := v0.25.3
SETUP_ENVTEST_BIN := setup-envtest
SETUP_ENVTEST := $(abspath $(TOOLS_BIN_DIR)/$(SETUP_ENVTEST_BIN)-$(SETUP_ENVTEST_VER))
SETUP_ENVTEST_PKG := sigs.k8s.io/controller-runtime/tools/setup-envtest

CONTROLLER_GEN_VER := v0.23.0
CONTROLLER_GEN_BIN := controller-gen
CONTROLLER_GEN := $(abspath $(TOOLS_BIN_DIR)/$(CONTROLLER_GEN_BIN)-$(CONTROLLER_GEN_VER))
CONTROLLER_GEN_PKG := sigs.k8s.io/controller-tools/cmd/controller-gen

KUSTOMIZE_VER := v5.8.3
KUSTOMIZE_BIN := kustomize
KUSTOMIZE := $(abspath $(TOOLS_BIN_DIR)/$(KUSTOMIZE_BIN)-$(KUSTOMIZE_VER))
KUSTOMIZE_PKG := sigs.k8s.io/kustomize/kustomize/v5

GOLANGCI_LINT_VER := v2.16.0
GOLANGCI_LINT_BIN := golangci-lint
GOLANGCI_LINT := $(abspath $(TOOLS_BIN_DIR)/$(GOLANGCI_LINT_BIN)-$(GOLANGCI_LINT_VER))
GOLANGCI_LINT_PKG := github.com/golangci/golangci-lint/v2/cmd/golangci-lint
# Toolchain golangci-lint must be built with; matches the go directive.
GO_TOOLCHAIN_VER := $(shell awk '/^go /{print $$2; exit}' go.mod)
# Kubernetes version used by envtest-based integration tests.
KUBEBUILDER_ENVTEST_KUBERNETES_VERSION ?= 1.34.0

HELM ?= helm
CAPI_OP_REPO ?= https://kubernetes-sigs.github.io/cluster-api-operator
JETSTACK_REPO ?= https://charts.jetstack.io
CAPI_OP_NAMESPACE ?= capi-operator-system
CAPI_OP_TIMEOUT ?= 5m
CAIO_SET ?= core.cluster-api.enabled=true,bootstrap.kubeadm.enabled=true,controlPlane.kubeadm.enabled=true

# limactl-agent (host-side) settings.
# CALI host agent port (c=99→9, a=97→7, l=108→8, i=105→5)
LIMA_AGENT_PORT ?= 9785
LIMA_AGENT_LOG ?= $(BIN_DIR)/limactl-agent.log

# Where the agent listens and how the in-cluster controller reaches it.
# Docker Desktop (macOS/Windows) resolves host.docker.internal from pods;
# Linux runners do not, so pods reach the host via the kind network's
# gateway IP and the agent must listen on a non-loopback interface.
KIND_NETWORK ?= kind
ifeq ($(shell uname -s),Linux)
LIMA_AGENT_LISTEN ?= 0.0.0.0:$(LIMA_AGENT_PORT)
else
LIMA_AGENT_LISTEN ?= 127.0.0.1:$(LIMA_AGENT_PORT)
endif

GITHUB_ACTOR ?= $(shell gh api user -q .login 2>/dev/null | grep -E '^[A-Za-z0-9-]+$$' | head -1)
# To configure run: gh auth refresh -s write:packages
GITHUB_TOKEN ?= $(shell gh auth token 2>/dev/null)

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: tidy
tidy: ## Run go tidy against the code.
	go mod tidy

.PHONY: fmt
fmt: ## Run go fmt against the code.
	go fmt ./...

.PHONY: generate
generate: $(CONTROLLER_GEN) ## Generate deepcopy code.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./..."

.PHONY: manifests
manifests: $(CONTROLLER_GEN) ## Generate RBAC roles and CRD manifests.
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd paths="./..." output:crd:artifacts:config=config/crd/bases output:rbac:artifacts:config=config/rbac

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: lint
lint: $(GOLANGCI_LINT) ## Run golangci-lint against the code.
	$(GOLANGCI_LINT) run

.PHONY: lint-fix
lint-fix: $(GOLANGCI_LINT) ## Run golangci-lint and apply automatic fixes.
	$(GOLANGCI_LINT) run --fix
.PHONY: test
test: vet ## Run tests.
	go test ./... -v -coverprofile=cover.out -covermode=atomic

.PHONY: envtest
envtest: $(SETUP_ENVTEST) ## Run tests against a local API server (envtest).
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(KUBEBUILDER_ENVTEST_KUBERNETES_VERSION) --print path)" \
		go test ./... -coverprofile=cover.out -covermode=atomic

.PHONY: e2e
e2e: ## Fast dev-loop test against the deployed controller; fails fast with diagnostics and cleans up.
	LIMA_AGENT_LOG=$(LIMA_AGENT_LOG) LIMA_AGENT_PORT=$(LIMA_AGENT_PORT) \
	RUN_NAME=$(RUN_NAME) GITHUB_ACTOR=$(GITHUB_ACTOR) GITHUB_TOKEN=$(GITHUB_TOKEN) \
		go test -tags=e2e ./test/e2e -count=1 -timeout 40m -v -ginkgo.v

##@ Build

.PHONY: build
build: generate ## Build manager binary.
	go build -ldflags="$(BUILD_LDFLAGS)" -o $(BIN_DIR)/manager main.go

.PHONY: build-agent
build-agent: ## Build the host-side limactl-agent binary.
	go build -ldflags="$(AGENT_LDFLAGS)" -o $(BIN_DIR)/limactl-agent ./cmd/limactl-agent

.PHONY: docker-build
docker-build: ## Build the manager container image.
	docker build -t $(IMG) .

.PHONY: run
run: agent-start ## Run the manager against the cluster in ~/.kube/config (requires the host limactl-agent).
	LIMA_AGENT_ENDPOINT=http://127.0.0.1:$(LIMA_AGENT_PORT) \
	go run -ldflags="$(BUILD_LDFLAGS)" ./main.go

##@ limactl-agent (host side)

.PHONY: agent-start
agent-start: build-agent ## Start the host-side limactl-agent in the background (idempotent).
	@if curl -sf http://127.0.0.1:$(LIMA_AGENT_PORT)/healthz >/dev/null 2>&1; then \
		echo "limactl-agent already running on 127.0.0.1:$(LIMA_AGENT_PORT)"; \
	else \
		echo "starting limactl-agent (log: $(LIMA_AGENT_LOG))"; \
		nohup $(BIN_DIR)/limactl-agent --listen $(LIMA_AGENT_LISTEN) \
			> $(LIMA_AGENT_LOG) 2>&1 & \
		for i in $$(seq 1 30); do \
			curl -sf http://127.0.0.1:$(LIMA_AGENT_PORT)/healthz >/dev/null 2>&1 && break; \
			sleep 0.5; \
		done; \
		curl -sf http://127.0.0.1:$(LIMA_AGENT_PORT)/healthz >/dev/null 2>&1 \
			|| { echo "limactl-agent failed to start; see $(LIMA_AGENT_LOG)"; cat $(LIMA_AGENT_LOG) 2>/dev/null; exit 1; }; \
		echo "limactl-agent is up on 127.0.0.1:$(LIMA_AGENT_PORT)"; \
	fi

.PHONY: agent-stop
agent-stop: ## Stop the host-side limactl-agent.
	-pkill -f "bin/limactl-agent" 2>/dev/null || true
	@echo "limactl-agent stopped"

##@ Release

.PHONY: kind-cluster
kind-cluster: ## Create a kind cluster for development.
	kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml

.PHONY: kind-delete
kind-delete: ## Delete the kind cluster used for development.
	kind delete cluster --name=cluster-api-provider-lima

.PHONY: clean-env
clean-env: agent-stop kind-delete ## Stop the host limactl-agent and delete the kind cluster (clean up the dev environment).

# Release bundle settings.
OUT_DIR ?= _out
RELEASE_IMG ?= ghcr.io/danil-grigorev/cluster-api-provider-lima
VERSION ?= $(shell git describe --tags --abbrev=0 2>/dev/null)

.PHONY: release-bundle
release-bundle: manifests $(KUSTOMIZE) ## Build the release bundle (metadata + components) into _out/.
	@: "$${MIN_SUPPORTED_PROVIDER_VERSION:?set MIN_SUPPORTED_PROVIDER_VERSION to the oldest supported series}"
	@: "$${VERSION:?no git tag found; set VERSION=vX.Y.Z}"
	rm -rf $(OUT_DIR)
	mkdir -p $(OUT_DIR)
	./hack/gen-metadata.sh "$(VERSION)"
	mv "infrastructure-lima-$(patsubst v%,%,$(VERSION))-metadata.yaml" $(OUT_DIR)/
	cp -R config $(OUT_DIR)/config
	cd $(OUT_DIR)/config/release && $(KUSTOMIZE) edit set image controller=$(RELEASE_IMG):$(VERSION)
	$(KUSTOMIZE) build $(OUT_DIR)/config/release > $(OUT_DIR)/infrastructure-lima-$(patsubst v%,%,$(VERSION))-components.yaml
	rm -rf $(OUT_DIR)/config

.PHONY: kind-load
kind-load: ## Load the manager image into the kind cluster.
	kind load docker-image $(IMG) --name=cluster-api-provider-lima
	kubectl -n cali-system rollout restart deploy/controller-manager 2>/dev/null || true

.PHONY: deploy-controller
deploy-controller: $(KUSTOMIZE)
	kubectl create namespace cali-system --dry-run=client -o yaml | kubectl apply -f -
	$(KUSTOMIZE) build config/default | kubectl apply --server-side -f -
ifeq ($(shell uname -s),Linux)
	@# Linux: override the host.docker.internal default with the kind
	@# network gateway so pods can reach the host limactl-agent. Prefer
	@# the IPv4 gateway; bracket the IPv6 gateway if that is all
	@# the network has.
	GW=$$(docker network inspect $(KIND_NETWORK) \
		-f '{{range .IPAM.Config}}{{.Gateway}}{{"\n"}}{{end}}' | grep -v ':' | head -1); \
	[ -n "$$GW" ] || GW=$$(docker network inspect $(KIND_NETWORK) \
		-f '{{(index .IPAM.Config 0).Gateway}}'); \
	case $$GW in *:*) GW="[$$GW]";; esac; \
	kubectl -n cali-system set env deploy/controller-manager \
		LIMA_AGENT_ENDPOINT=http://$$GW:$(LIMA_AGENT_PORT)
endif

.PHONY: capi-operator
capi-operator: ## Install cert-manager and the Cluster API operator.
	$(HELM) repo add capi-operator $(CAPI_OP_REPO) || true
	$(HELM) repo add jetstack $(JETSTACK_REPO) --force-update || true
	$(HELM) repo update
	$(HELM) upgrade --install cert-manager jetstack/cert-manager \
		--namespace cert-manager --create-namespace \
		--set crds.enabled=true --wait --timeout $(CAPI_OP_TIMEOUT)
	$(HELM) upgrade --install capi-operator capi-operator/cluster-api-operator \
		--namespace $(CAPI_OP_NAMESPACE) --create-namespace \
		$(if $(CAIO_SET),--set $(CAIO_SET),) \
		--wait --timeout $(CAPI_OP_TIMEOUT)

.PHONY: wait-capi
wait-capi: ## Wait until the Cluster API operator has installed the CAPI CRDs.
	@for crd in clusters.cluster.x-k8s.io machines.cluster.x-k8s.io machinedeployments.cluster.x-k8s.io kubeadmcontrolplanes.controlplane.cluster.x-k8s.io kubeadmconfigtemplates.bootstrap.cluster.x-k8s.io; do \
		echo "waiting for CRD $$crd"; \
		until kubectl get crd $$crd >/dev/null 2>&1; do sleep 2; done; \
		kubectl wait --for=condition=Established --timeout=$(CAPI_OP_TIMEOUT) crd/$$crd; \
	done

.PHONY: deploy
deploy: manifests kind-cluster capi-operator wait-capi docker-build kind-load deploy-controller ## Full dev loop: kind cluster, CAPI operator, image, controller. Start the host agent separately with `make agent-start` or `limactl-agent install`.

##@ Dependencies

$(TOOLS_BIN_DIR):
	mkdir -p $(TOOLS_BIN_DIR)

$(CONTROLLER_GEN): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install -ldflags="-w" $(CONTROLLER_GEN_PKG)@$(CONTROLLER_GEN_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/controller-gen $(CONTROLLER_GEN)

$(SETUP_ENVTEST): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install -ldflags="-w" $(SETUP_ENVTEST_PKG)@$(SETUP_ENVTEST_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/setup-envtest $(SETUP_ENVTEST)

$(KUSTOMIZE): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install -ldflags="-w" $(KUSTOMIZE_PKG)@$(KUSTOMIZE_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/kustomize $(KUSTOMIZE)

# Build golangci-lint with the toolchain the module targets: the binary
# refuses to lint modules whose go directive is newer than its own build,
# and GOTOOLCHAIN=auto would silently pick the older system Go.
$(GOLANGCI_LINT): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOTOOLCHAIN=go$(GO_TOOLCHAIN_VER) GOBIN=$(TOOLS_BIN_DIR) go install -ldflags="-w" $(GOLANGCI_LINT_PKG)@$(GOLANGCI_LINT_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/golangci-lint $(GOLANGCI_LINT)
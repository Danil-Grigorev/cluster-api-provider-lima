# Image URL to use all building/pushing image targets
IMG ?= controller:latest

# BUILD_LDFLAGS for the manager binary. Note: the Go 1.26 darwin/arm64 linker
# has a known bug ("combining dwarf failed: no room to add dwarf info")
# that is worked around by stripping DWARF with -w. Override with
# BUILD_LDFLAGS="" once the toolchain is fixed.
BUILD_LDFLAGS ?= -w

# Setting SHELL to bash allows bash commands to be executed via recipes.
SHELL := /usr/bin/env bash -o nounset -o pipefail -c

# Directories.
BIN_DIR := $(abspath bin)
TOOLS := $(abspath tools)
TOOLS_BIN_DIR := $(TOOLS)/bin

# Tool versions, pinned to match Cluster API v1.14.x.
SETUP_ENVTEST_VER := v0.24.1
SETUP_ENVTEST_BIN := setup-envtest
SETUP_ENVTEST := $(abspath $(TOOLS_BIN_DIR)/$(SETUP_ENVTEST_BIN)-$(SETUP_ENVTEST_VER))
SETUP_ENVTEST_PKG := sigs.k8s.io/controller-runtime/tools/setup-envtest

CONTROLLER_GEN_VER := v0.21.0
CONTROLLER_GEN_BIN := controller-gen
CONTROLLER_GEN := $(abspath $(TOOLS_BIN_DIR)/$(CONTROLLER_GEN_BIN)-$(CONTROLLER_GEN_VER))
CONTROLLER_GEN_PKG := sigs.k8s.io/controller-tools/cmd/controller-gen

KUSTOMIZE_VER := v5.7.1
KUSTOMIZE_BIN := kustomize
KUSTOMIZE := $(abspath $(TOOLS_BIN_DIR)/$(KUSTOMIZE_BIN)-$(KUSTOMIZE_VER))
KUSTOMIZE_PKG := sigs.k8s.io/kustomize/kustomize/v5

# Kubernetes version used by envtest-based integration tests.
KUBEBUILDER_ENVTEST_KUBERNETES_VERSION ?= 1.34.0

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: tidy
tidy: ## Run go tidy against the code.
	go mod tidy

.PHONY: generate
generate: $(CONTROLLER_GEN) ## Generate deepcopy code.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./..."

.PHONY: manifests
manifests: $(CONTROLLER_GEN) ## Generate RBAC roles and CRD manifests.
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd paths="./..." output:crd:artifacts:config=config/crd/bases output:rbac:artifacts:config=config/rbac

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: vet ## Run tests.
	go test ./... -coverprofile=cover.out -covermode=atomic

.PHONY: envtest
envtest: $(SETUP_ENVTEST) ## Run tests against a local API server (envtest).
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(KUBEBUILDER_ENVTEST_KUBERNETES_VERSION) --print default)" \
		go test ./... -coverprofile=cover.out -covermode=atomic

##@ Build

.PHONY: build
build: generate ## Build manager binary.
	go build -ldflags="$(BUILD_LDFLAGS)" -o $(BIN_DIR)/manager main.go

.PHONY: run
run: generate manifests ## Run the controller against the cluster in ~/.kube/config.
	go run -ldflags="$(BUILD_LDFLAGS)" ./main.go

##@ Release

.PHONY: kind-cluster
kind-cluster: ## Create a kind cluster for development.
	kind create cluster --name=cluster-api-provider-lima

.PHONY: deploy
deploy: manifests kind-cluster ## Deploy the controller to the kind cluster.
	$(KUSTOMIZE) build config/default | kubectl apply --server-side -f -

##@ Dependencies

$(TOOLS_BIN_DIR):
	mkdir -p $(TOOLS_BIN_DIR)

$(CONTROLLER_GEN): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install $(CONTROLLER_GEN_PKG)/cmd/controller-gen@$(CONTROLLER_GEN_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/controller-gen $(CONTROLLER_GEN)

$(SETUP_ENVTEST): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install $(SETUP_ENVTEST_PKG)@$(SETUP_ENVTEST_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/setup-envtest $(SETUP_ENVTEST)

$(KUSTOMIZE): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install $(KUSTOMIZE_PKG)@$(KUSTOMIZE_VER); \
	rm -rf $$TMP_DIR; \
	mv $(TOOLS_BIN_DIR)/kustomize $(KUSTOMIZE)
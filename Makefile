# Image URL to use all building/pushing image targets
IMG ?= controller:latest

# BUILD_LDFLAGS for the manager binary. Note: the Go 1.27 darwin/arm64 linker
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

# lima-agent (host-side) settings.
LIMA_AGENT_PORT ?= 7788
LIMA_AGENT_TOKEN_FILE ?= $(HOME)/.lima-agent-token
LIMA_AGENT_LOG ?= $(BIN_DIR)/lima-agent.log
LIMA_AGENT_TEMPLATES ?= default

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

.PHONY: build-agent
build-agent: ## Build the host-side lima-agent binary.
	go build -ldflags="$(BUILD_LDFLAGS)" -o $(BIN_DIR)/lima-agent ./cmd/lima-agent

.PHONY: docker-build
docker-build: ## Build the manager container image.
	docker build -t $(IMG) .

.PHONY: run
run: agent-start ## Run the manager against the cluster in ~/.kube/config (requires the host lima-agent).
	LIMA_AGENT_ENDPOINT=http://127.0.0.1:$(LIMA_AGENT_PORT) \
	LIMA_AGENT_TOKEN="$$(cat $(LIMA_AGENT_TOKEN_FILE))" \
	go run -ldflags="$(BUILD_LDFLAGS)" ./main.go

##@ lima-agent (host side)

.PHONY: agent-token
agent-token: ## Create the lima-agent token file if it does not exist.
	@test -f $(LIMA_AGENT_TOKEN_FILE) \
		|| (head -c 32 /dev/urandom | base64 > $(LIMA_AGENT_TOKEN_FILE) && chmod 600 $(LIMA_AGENT_TOKEN_FILE) && echo "created $(LIMA_AGENT_TOKEN_FILE)")

.PHONY: agent-start
agent-start: build-agent agent-token ## Start the host-side lima-agent in the background (idempotent).
	@if curl -sf http://127.0.0.1:$(LIMA_AGENT_PORT)/healthz >/dev/null 2>&1; then \
		if curl -sf -H "Authorization: Bearer $$(cat $(LIMA_AGENT_TOKEN_FILE))" \
			http://127.0.0.1:$(LIMA_AGENT_PORT)/version >/dev/null 2>&1; then \
			echo "lima-agent already running on 127.0.0.1:$(LIMA_AGENT_PORT)"; \
		else \
			echo "ERROR: port $(LIMA_AGENT_PORT) is occupied by an agent with a different token."; \
			echo "Run 'make agent-stop' (or free the port), then retry."; \
			exit 1; \
		fi; \
	else \
		echo "starting lima-agent (log: $(LIMA_AGENT_LOG))"; \
		nohup $(BIN_DIR)/lima-agent --listen 127.0.0.1:$(LIMA_AGENT_PORT) \
			--token-file $(LIMA_AGENT_TOKEN_FILE) \
			--allow-templates $(LIMA_AGENT_TEMPLATES) \
			> $(LIMA_AGENT_LOG) 2>&1 & \
		for i in $$(seq 1 30); do \
			curl -sf http://127.0.0.1:$(LIMA_AGENT_PORT)/healthz >/dev/null 2>&1 && break; \
			sleep 0.5; \
		done; \
		curl -sf http://127.0.0.1:$(LIMA_AGENT_PORT)/healthz >/dev/null 2>&1 \
			|| { echo "lima-agent failed to start; see $(LIMA_AGENT_LOG)"; exit 1; }; \
		echo "lima-agent is up on 127.0.0.1:$(LIMA_AGENT_PORT)"; \
	fi

.PHONY: agent-stop
agent-stop: ## Stop the host-side lima-agent.
	-pkill -f "bin/lima-agent" 2>/dev/null || true
	@echo "lima-agent stopped"

##@ Release

.PHONY: kind-cluster
kind-cluster: ## Create a kind cluster for development.
	kind create cluster --name=cluster-api-provider-lima --config=deploy/kind-config.yaml

.PHONY: kind-delete
kind-delete: ## Delete the kind cluster used for development.
	kind delete cluster --name=cluster-api-provider-lima

.PHONY: clean-env
clean-env: agent-stop kind-delete ## Stop the host lima-agent and delete the kind cluster (clean up the dev environment).

.PHONY: kind-load
kind-load: ## Load the manager image into the kind cluster.
	kind load docker-image $(IMG) --name=cluster-api-provider-lima
	kubectl -n cali-system rollout restart deploy/controller-manager 2>/dev/null || true

.PHONY: deploy-controller
deploy-controller: $(KUSTOMIZE)
	kubectl create namespace cali-system --dry-run=client -o yaml | kubectl apply -f -
	kubectl -n cali-system create secret generic lima-agent-token \
		--from-file=token=$(LIMA_AGENT_TOKEN_FILE) --dry-run=client -o yaml | kubectl apply -f -
	$(KUSTOMIZE) build config/default | kubectl apply --server-side -f -

.PHONY: deploy
deploy: manifests kind-cluster docker-build kind-load agent-start deploy-controller ## Full dev loop: kind cluster, image, host lima-agent, controller.

##@ Dependencies

$(TOOLS_BIN_DIR):
	mkdir -p $(TOOLS_BIN_DIR)

$(CONTROLLER_GEN): | $(TOOLS_BIN_DIR)
	TMP_DIR=$$(mktemp -d); cd $$TMP_DIR; \
	go mod init tmp; \
	GOBIN=$(TOOLS_BIN_DIR) go install -ldflags="-w" $(CONTROLLER_GEN_PKG)/cmd/controller-gen@$(CONTROLLER_GEN_VER); \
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
# Design: OCI release + Cluster API Operator installation

Status: proposal. Scope: release tooling (workflows, Makefile) and user-facing install via [cluster-api-operator](https://github.com/kubernetes-sigs/cluster-api-operator). One controller-code change only: hostNetwork support (see 4.2).

## 1. Problem

Installing this provider today means clusterctl: fetch YAML from GitHub, run `clusterctl init --infrastructure lima`. We want the Cluster API Operator path instead — no clusterctl at all. The operator pulls manifests from an OCI artifact using plain registry credentials.

## 2. What we publish

Per release, one OCI artifact with two files, named per the operator's convention:

```
/infrastructure-lima-v0.1.0-metadata.yaml
/infrastructure-lima-v0.1.0-components.yaml
```

**metadata.yaml** — generated at tag time by `hack/gen-metadata.sh`, never hand-maintained. It lists every released minor from the oldest supported up to the current, each mapped to its CAPI contract. Why that matters: these entries ARE the upgrade path — upgrading 0.1 → 0.3 needs 0.2 present too, so skipping a series breaks upgrades through it. Therefore old tags/artifacts must never be deleted. The floor comes from repo variable `MIN_SUPPORTED_PROVIDER_VERSION`; unknown series = hard failure, no guessing. go.mod stays the source of truth for the current contract.

**components.yaml** — CRDs + RBAC + webhook + deployment for exactly this version, built from `config/crd`, `config/rbac`, `config/manager` via `make manifests`, assembled with kustomize.

Rules: filenames carry the git tag verbatim (`v0.2.0` → `infrastructure-lima-v0.2.0-*`). One artifact = one version; `latest` is the same content retagged. Multiple versions in one artifact? Rejected for now — releases are frequent and small.

## 3. Build & push pipeline

New workflow `.github/workflows/release.yml`, on `v*` tags:

1. Compute `VERSION`; guard that the tag matches the repo version.
2. `hack/gen-metadata.sh $VERSION` → full releaseSeries file. Fail loudly on any gap or unknown pin.
3. `make manifests`, then kustomize → `infrastructure-lima-${VERSION#v}-components.yaml`, injecting the controller image ref for this exact tag.
4. `oras push ghcr.io/<repo>-provider-manifests:${VERSION} infrastructure-lima-*` — no Dockerfile, just files (see 4.4). Record tag and digest.
5. Attach both raw files as GitHub release assets (clusterctl users keep working).
6. Print the image ref for the README.

Registry: GHCR public, `GITHUB_TOKEN` only. When this lands, delete the static root metadata.yaml. Local parity: `make release-bundle` runs the same steps into `_out/`, so CI and dev produce identical artifacts.

## 4. User install flow

Install the Cluster API Operator once (helm or their manifest), then create one object:

```yaml
apiVersion: infrastructure.x-k8s.io/v1alpha2
kind: InfrastructureProvider
metadata:
  name: lima
spec:
  version: v0.2.0
  fetchConfig:
    oci: ghcr.io/danil-grigorev/cluster-api-provider-lima-provider-manifests:v0.2.0
  configSecret:
    name: lima-vars          # REQUIRED — see 4.1
```

The operator pulls the artifact, substitutes variables from the secret, renders, applies. Upgrade = bump `spec.version`. Air-gapped: `kubectl operator preload --infrastructure=lima -u <image>` seeds a ConfigMap; nothing else changes.

### 4.1 Lima-agent connectivity (configSecret required)

The controller reaches limactl-agent over HTTP at `LIMA_AGENT_ENDPOINT` (main.go, os.Getenv, exit(1) if empty). Decision: components.yaml ALWAYS ships the literal `${LIMA_AGENT_ENDPOINT}` placeholder — no baked default, ever. The secret is the single source of truth because we cannot guess your topology. Empty endpoint fails fast at startup, not silently.

Released fragment:

```yaml
env:
- name: LIMA_AGENT_ENDPOINT
  value: ${LIMA_AGENT_ENDPOINT}
```

User side, every install:

```yaml
apiVersion: v1
kind: Secret
metadata: {name: lima-vars, namespace: capi-lima-system}
stringData:
  LIMA_AGENT_ENDPOINT: http://host.docker.internal:9785   # macOS/Docker Desktop
  # kind/Linux: http://172.18.0.1:9785
---
apiVersion: infrastructure.x-k8s.io/v1alpha2
kind: InfrastructureProvider
metadata: {name: lima}
spec:
  version: v0.2.0
  fetchConfig: {oci: "ghcr.io/<repo>-provider-manifests:v0.2.0"}
  configSecret: {name: lima-vars, namespace: capi-lima-system}
```

Same files work under clusterctl init too (shell env does substitution there). Verified: only main.go touches the endpoint, so zero code change needed.

### 4.2 Host networking for the manager (the one code change)

Docker Desktop resolves `host.docker.internal` from pods. Plain Linux nodes don't have that alias — a pod can't reach a host-local agent at all without help.

Changes:

1. Add `hostNetwork: true` support to the manager deployment (ship it set, or document an operator `manifestPatches` one-liner for non-Docker installs; port-collision tradeoff accepted only if default).
2. With hostNetwork, the secret value becomes `http://127.0.0.1:9785`. Docs say so; no magic mapping.
3. Deferred: a proper `spec.hostNetwork` field — operator patches already cover this today.

### 4.3 Release process across ALL components (no drift)

Three artifacts ship from ONE tag, ONE workflow run:

| Component | Artifact | Runs where |
|---|---|---|
| Controller | OCI image `ghcr.io/<repo>:vX.Y.Z` | management-cluster pod |
| Manifest bundle | OCI artifact `-provider-manifests:vX.Y.Z` | pulled into ConfigMaps |
| limactl-agent | GitHub release binary + autostart units | user host/VM, outside the cluster |

Controller and agent speak a private HTTP protocol. Rules:

1. One tag produces all three. No separate releases.
2. limactl-agent can't be deployed by manifests (that's its job) — user installs it via the `install.sh` one-liner in section 4.3b. No version handshake or pinning between agent and controller: users upgrade both together as a pair from the same tag.
3. components.yaml pins the image matching the tag, injected at build time — never stale.
4. Release notes list the triplet: controller digest, manifest image, agent checksums.

Order of implementation: manifest pipeline first; agent CI only gains asset upload.

### 4.3b Installing limactl-agent locally (curl installer)

The client needs limactl-agent on the host BEFORE anything runs, so there must be a one-liner. Pattern used across the ecosystem (kind, krew, hugo-style): repo hosts `install.sh` at root, release workflow attaches binaries; installer detects OS/arch, downloads matching release asset, installs to `/usr/local/bin`:

```bash
curl -sSL https://raw.githubusercontent.com/Danil-Grigorev/cluster-api-provider-lima/main/install.sh | sh
# or pin: ... | sh -s -- v0.2.0
```

Script responsibilities (keep it ~60 lines of POSIX sh):

1. Detect `uname -s` / `uname -m` → darwin-arm64, darwin-amd64, linux-amd64, linux-arm64 (matches goreleaser matrix in 4.4 exactly; fail loudly otherwise).
2. Resolve version: arg > `$INSTALL_VERSION` > latest via GitHub API redirect (`https://github.com/<repo>/releases/latest/download/<asset>` avoids parsing JSON with jq-less scripts).
3. Download asset into temp dir, verify checksum if `checksums.txt` present (optional but free).
4. `install -m 0755` into `$INSTALL_DIR` (default `/usr/local/bin`, overridable by env for users without sudo).
5. Print next step: run `limactl-agent install` to register autostart, or just put it in PATH.

CI wiring: `install.sh` committed once; release.yml uploads goreleaser assets INCLUDING a published `checksums.txt` as a GitHub release asset (goreleaser generates this natively) — so users can verify by hand (`sha256sum -c`) even without the installer. The installer verifies when it can, but the checksum is a first-class release artifact regardless. Installer then never changes between releases — no drift.

Note: limactl-agent itself has self-installing subcommands (`limactl-agent install/uninstall` for launchd/systemd), which is SEPARATE from getting the binary on the machine. Two steps, both needed: curl-install the binary once, then let it register itself. Doc says this plainly in README.

### 4.3c Provider scaffold command inside limactl-agent

The manifest bundle still has to become a live InfrastructureProvider CR — today users hand-write YAML. Fold that into the curl-installed binary so it's a guided workflow instead:

```bash
limactl-agent install --provider \
  [--host localhost] [--port 9785] \   # prompts when omitted; defaults shown are the auto-picks
  [--version v0.2.0]                  # default: latest
  [--namespace capi-lima-system]
```

What it does, stepwise (the CLI asks only what's missing):

1. Detects/validates kubeconfig context → ask "which cluster?" if ambiguous.
2. Ask host:port of the running limactl-agent (defaults: `localhost:9785`; probes it and warns on failure but proceeds — agent may start later).
3. Build the Secret (`LIMA_AGENT_ENDPOINT`) + `InfrastructureProvider` CR with fetchConfig.oci pointing at `<repo>-provider-manifests:<version>`; apply via kubectl under the hood.
4. Print what was applied + `kubectl get infrastructureprovider` next-check hint.

Implementation lives in `cmd/limactl-agent` (same static binary as everything else); no new deps beyond reading YAML templates — embed the two template files with go:embed, render with fmt/text/template. Prompt library kept tiny (survey/promptui or plain bufio reads on stdin; non-TTY falls back to flags-only mode, CI-friendly).

So the full journey after curl is exactly two commands: `curl ... | sh`, then `limactl-agent install --provider` (registers autostart and scaffolds the provider CR). No hand-written YAML anywhere in the happy path.

### 4.4 Multi-arch & tooling choices (evaluated against three real projects)

Checked how each project actually does it — local clones + rancher/turtles workflow source:

**cluster-api-operator** (the operator we target): goreleaser-action v7 with `.goreleaser.yaml` building the CLI binary for linux/darwin/windows × amd64/arm64; a `before: hooks: make release` renders manifests via kustomize into `out/`; softprops/action-gh-release uploads components + archives as draft release. No registry OCI dance for themselves at all.

**rke2**: no goreleaser. Their `rancher/ecm-distro-tools/publish-image` action handles `platforms: linux/amd64,linux/arm64` internally (buildx), then plain `oras push` for the component files, then `gh release` assets. Bundle = files only.

**turtles** (upstream, no goreleaser either): a job matrix builds `-linux-amd64` / `-linux-arm64` tags separately, then a merge job runs `docker buildx imagetools create -t ...:<tag>` joining both into one multi-arch tag. Cosign signing happens after merge (we skip; out of scope per section 6).

**Our pick — the simplest thing that works for all three artifacts:**

All binaries built STATIC — CGO_ENABLED=0 everywhere: limactl-agent via goreleaser env (same as cluster-api-operator's config), and the manager image likewise (already true today: `CGO_ENABLED=0` + `distroless/static`). Local `make build-agent` should get the same flag for parity. Static linking keeps artifacts portable across any host/VM without glibc version drama.

1. Controller image: ONE step of `docker/build-push-action` with `platforms: linux/amd64,linux/arm64`. Buildx produces the manifest list natively — no turtles-style merge job needed since we have exactly one image. Turtles' matrix+merge exists because they publish several registries; we don't. This stays linux-only on purpose: the controller always runs IN a cluster, and Docker can't run a darwin container — even on a Mac, it's a Linux VM under the hood.
2. Manifest bundle: `oras push`, files only, zero Dockerfile (rke2 pattern). Arch-neutral by construction.
3. limactl-agent binaries: **goreleaser**, full set including Darwin — cross-compiles `darwin/arm64` AND `darwin/amd64` (Rosetta/CIFusion VMs), plus `linux/amd64`, `linux/arm64`, with checksums. Modeled on cluster-api-operator's config minus windows. goreleaser-action v7, run AFTER the image build so both land in the same workflow. Note: agent must match the Lima VM arch, which on Apple Silicon means arm64 guests unless you deliberately emulate amd64.

Single workflow order: gen-metadata → kustomize+inject → oras push bundle → buildx manager image → goreleaser agent binaries → gh release with everything attached.

### 4.5 Generating metadata (script draft)

`hack/gen-metadata.sh` doesn't exist yet. Draft:

```bash
#!/usr/bin/env bash
# hack/gen-metadata.sh v0.2.0
set -euo pipefail
VERSION="${1:?usage: gen-metadata.sh v0.2.0}"
FLOOR="${MIN…ION:?set MIN_SUPPORTED_PROVIDER_VERSION}"

# Contract table: provider major.minor -> CAPI contract. Extend per series.
contract_for() {
  case "$1" in
    0.1) echo v1beta21 ;;   # extend per released series
    *) return 1 ;;          # unknown -> fail loudly, never guess
  }
}

out="infrastructure-lima-${VERSION#v}-metadata.yaml"
{
  echo "apiVersion: clusterctl.cluster.x-k8s.io/v1alpha3"
  echo "kind: Metadata"
  echo "releaseSeries:"
  # walk every minor from FLOOR up to VERSION over `git tag -l 'v*'`;
  # emit entries via contract_for; abort on any gap.
} > "$out"
```

Both the argument and the floor variable are mandatory. A silent default here IS the drift bug we're killing.

## 5. Version skew policy

The operator pre-flight checks CAPI contract vs core provider itself. Our presubmit only runs the generator: prove go.mod parses and every supported series maps to a known contract.

## 6. Tasks

- [ ] `hack/gen-metadata.sh` (draft in 4.5)
- [ ] `release.yml` (gen-metadata → bundle → oras push → multi-arch manager → gh release)
- [ ] Delete static root metadata.yaml once generation lands
- [ ] Inject controller image ref into components.yaml at bundle time
- [ ] Makefile `release-bundle` target
- [ ] hostNetwork support for manager (4.2)
- [ ] goreleaser config for limactl-agent (copy cluster-api-operator pattern, no windows; CGO_ENABLED=0)
- [ ] README: operator install snippet replacing clusterctl instructions
- [ ] `install.sh` curl installer at repo root (section 4.3b) + goreleaser checksums.txt asset
- [ ] `limactl-agent install --provider` subcommand: register autostart + scaffold Secret and InfrastructureProvider CR (section 4.3c, go:embed templates, prompts or flags)
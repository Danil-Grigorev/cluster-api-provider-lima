#!/usr/bin/env bash
# Generate the clusterctl metadata file for a release.
#
# Usage: hack/gen-metadata.sh v0.2.0
#
# Requires MIN_SUPPORTED_PROVIDER_VERSION in the environment: the oldest
# released minor series that must appear in the output. The floor is the
# upgrade path; unknown or missing series are a hard failure.
set -euo pipefail

VERSION="${1:?usage: gen-metadata.sh v0.2.0}"
FLOOR="${MIN_SUPPORTED_PROVIDER_VERSION:?set MIN_SUPPORTED_PROVIDER_VERSION}"

case "$VERSION" in
v[0-9]*) ;;
*) echo "gen-metadata: version must look like vMAJOR.MINOR.PATCH, got: $VERSION" >&2; exit 1 ;;
esac

case "$FLOOR" in
[0-9]*.[0-9]*) ;;
*) echo "gen-metadata: MIN_SUPPORTED_PROVIDER_VERSION must look like MAJOR.MINOR, got: $FLOOR" >&2; exit 1 ;;
esac

# Contract table: provider major.minor -> CAPI contract. Extend per series.
contract_for() {
	case "$1" in
	0.1) echo v1beta21 ;;
	*) return 1 ;;
	esac
}

tag_minor() { echo "${1#v}" | cut -d. -f1-2; }

floor_major="${FLOOR%%.*}"
floor_minor="${FLOOR##*.}"

# Walk every minor from the floor up to the released version over the
# local git tags; a missing series means the upgrade path is broken.
declare -a seen=()
while IFS= read -r tag; do
	seen+=("$(tag_minor "$tag")")
done < <(git tag -l 'v*' | sort -V)

series=()
for ((minor = floor_minor; ; minor++)); do
	key="${floor_major}.${minor}"
	contract="$(contract_for "$key" || true)"
	if [ -z "$contract" ]; then
		echo "gen-metadata: no CAPI contract known for series $key" >&2
		exit 1
	fi

	found=false
	for s in ${seen[@]+"${seen[@]}"}; do
		if [ "$s" = "$key" ]; then
			found=true
		fi
	done
	if ! $found; then
		echo "gen-metadata: released series $key is missing from the git tags" >&2
		exit 1
	fi

	series+=("$key $contract")

	if [ "$key" = "$(tag_minor "$VERSION")" ]; then
		break
	fi
done

out="infrastructure-lima-${VERSION#v}-metadata.yaml"
{
	echo "apiVersion: clusterctl.cluster.x-k8s.io/v1alpha3"
	echo "kind: Metadata"
	echo "releaseSeries:"
	for entry in ${series[@]+"${series[@]}"}; do
		read -r major_min contract <<<"$entry"
		echo "  - major: ${major_min%%.*}"
		echo "    minor: ${major_min##*.}"
		echo "    contract: $contract"
	done
} >"$out"

echo "gen-metadata: wrote $out (${#series[@]} series, floor $FLOOR, current $(tag_minor "$VERSION"))"
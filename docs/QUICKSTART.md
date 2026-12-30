# Quick Start

The install steps below retain the released Secret workflow. For the opt-in source build see [OIDC offline validation](OIDC.md). Do not combine the two credential sources.

**Worker trust boundary.** Reserve `capa-workers` for platform administrators.
Check namespace and cluster grants before storing bootstrap data. Deny tenant
access to Secrets, pod creation, CAPI writes and role delegation. Never copy
an installation or admin kubeconfig. Stop on an existing namespace until
ownership is verified. See [the migration and OLM checklist](OPERATOR-BUNDLE.md).
The released v0.1.26 still uses a Secret informer. On a new source build
only, use [the named bootstrap reader](OPERATOR-BUNDLE.md#bootstrap-secret-access).
Keep the Worker API client separate. The installer manages its expiry and rotation.

> Upgrading existing workers to v0.1.26? First [audit ECS ownership](RESOURCE-IDENTITY.md).
> Resolve incomplete creates and missing identity tags before resuming scaling.


Get hands-on with the Alibaba Cloud infrastructure provider in the order that
wastes the least of your time:

1. **[See it work in ~5 minutes](#1-see-it-work-in-5-minutes-no-cloud-account)** — one command, on your laptop, **no Alibaba account and no ECS spend**.
2. **[Use it for real](#2-use-it-for-real)** — install it against a real management cluster and bring up worker machines.
3. **[Pick the right project](#3-which-project-do-i-need)** — this provider is one piece; the storage driver and the full OpenShift-on-Alibaba install live in sibling repos.

> **Unofficial, community-maintained.** Not affiliated with or endorsed by
> Alibaba Cloud, Red Hat, or OpenShift. Apache-2.0, provided as-is.

---

## 1. See it work in 5 minutes (no cloud account)

This spins up a throwaway [kind](https://kind.sigs.k8s.io/) cluster on your
machine, installs **this provider** through `clusterctl`, applies a day-2 worker
pool, and asserts the whole path actually works — install → render → webhook
admission → the external control plane reconciles → the machine reaches the
Alibaba SDK. **Hermetic: dummy credentials, nothing is provisioned in the cloud.**

**Prerequisites** (all `brew install …` on macOS): `kind`, `clusterctl` (v1.12.7 in CI),
`kubectl`, `python3`, PyYAML, and a container runtime — Docker if present, otherwise
Podman (bump the Podman machine to ≥ 4 GiB).

```sh
make demo
```

You'll watch it print `PASS` for each stage and finish with
`ALL SMOKE ASSERTIONS PASSED`:

| Stage | What it proves |
|---|---|
| `[install]` | `clusterctl init` installs the provider; the controller Deployment goes Available (CRDs + controller + webhooks up). |
| `[render]` | `clusterctl generate cluster` renders the expected worker-pool objects. |
| `[admission]` | `kubectl apply` of the rendered CRs is admitted by the validating/defaulting webhooks. |
| `[reconcile]` | the externally-managed `AlibabaCloudControlPlane` reconciles to `controlPlaneInitialized=true` and CAPI core propagates it onto the `Cluster`. |
| `[cloud-call]` | the `AlibabaCloudMachine` reaches the Alibaba SDK and fails *cleanly* on the dummy credentials — proving the path got all the way to the cloud client without crash-looping. |

Want to poke at the cluster afterwards instead of tearing it down:

```sh
KEEP_CLUSTER=1 make demo
export KUBECONFIG="$(mktemp)"
kind get kubeconfig --name capa-smoke > "$KUBECONFIG"
kubectl get clusters.cluster.x-k8s.io -A
kind delete cluster --name capa-smoke
```

CI loads the commit image into kind with zero workers and skips the SDK stage.
The local demo uses `make test-clusterctl-smoke`. CI also checks the static
worker examples against a local API server with `make test-integration`.

---

## 2. Use it for real

Once the demo makes sense, the full walkthrough — Alibaba prerequisites,
credentials, importing the RHCOS image, worker bootstrap data, verification, and
troubleshooting — is in **[GETTING-STARTED.md](GETTING-STARTED.md)**.

The condensed path:

```sh
# 1. Point clusterctl at the released provider artifacts and install it
#    (clusterctl pulls in cert-manager + CAPI core automatically):
# Use a dedicated config so existing providers remain untouched.
mkdir -p "$HOME/.cluster-api"
cat > "$HOME/.cluster-api/alibabacloud-v0.1.26.yaml" <<'EOF'
providers:
  - name: alibabacloud
    url: https://github.com/SammZhu/openshift-capi-alicloud/releases/download/v0.1.26/infrastructure-components.yaml
    type: InfrastructureProvider
EOF
# Fresh management cluster. Verify the context and use clusterctl v1.12.7.
# CREDENTIALS_FILE is a protected local env file outside Git with
# ALIBABA_CLOUD_ACCESS_KEY_ID and ALIBABA_CLOUD_ACCESS_KEY_SECRET.
kubectl config current-context &&
  kubectl create namespace capa-system --dry-run=client -o yaml | kubectl apply -f - &&
  kubectl -n capa-system create secret generic alibaba-creds --from-env-file="${CREDENTIALS_FILE:?}" &&
  clusterctl init --core cluster-api:v1.12.7 --bootstrap kubeadm:v1.12.7 --control-plane kubeadm:v1.12.7 --config "$HOME/.cluster-api/alibabacloud-v0.1.26.yaml" --infrastructure alibabacloud:v0.1.26 &&
  kubectl -n capa-system rollout status deployment/capa-controller-manager --timeout=180s
```

The Deployment requires the Secret at startup. If it exists, stop and verify
its owner, account and credential mode. Skip only the Secret creation step
after verification. For an existing OpenShift installation use the original
Ansible flow instead of initializing another CAPI stack.

### 2. Prepare worker bootstrap data

Use a dedicated management namespace (the examples use `capa-workers`) and an unused
cluster name (`demo`). Prepare the existing
cluster's worker Ignition as described in [Getting started](GETTING-STARTED.md).
Ensure CAPI has workload API access through the `demo-kubeconfig` Secret in that
namespace. Keep kubeconfig and bootstrap data out of Git. Skip creation if the
correct bootstrap Secret already exists.

```sh
kubectl create namespace capa-workers &&
kubectl -n capa-workers create secret generic caworkers-bootstrap --from-file=value=./worker-bootstrap.ign
```

### 3. Choose one topology and verify before applying

From the source checkout, select [one zone](../examples/capi-machinedeployment.yaml)
or [three zones](../examples/capi-machinedeployment-multiaz.yaml). Both define the
same cluster and shared template. Use only one file. Match the external control
plane version, endpoint, network, instance type and RAM role to your environment.
Review the worker-only health check and automatic remediation before applying.
Each deployment requests one billable ECS instance.

```sh
cp examples/capi-machinedeployment.yaml my-workers.yaml
# For three zones use examples/capi-machinedeployment-multiaz.yaml as the source instead.
vi my-workers.yaml
if test -s my-workers.yaml && ! grep -q FILL_IN my-workers.yaml; then
  kubectl apply --dry-run=server --validate=strict -f my-workers.yaml &&
    kubectl apply -f my-workers.yaml
fi
kubectl -n capa-workers get machinedeployments.cluster.x-k8s.io,machines.cluster.x-k8s.io,alibabacloudmachines
```

### 4. Scale one worker pool

```sh
kubectl -n capa-workers scale machinedeployments.cluster.x-k8s.io demo-workers-a --replicas=2
```

Use `demo-workers-b` or `demo-workers-c` for the additional zones. Track desired
replicas in the source manifest before reapplying. Run `make test-integration`
to check both files and interrupted provisioning locally with envtest and fake
ECS. The first run downloads test tools and binaries.

- **`clusterctl` details** (override layout, `clusterctl generate cluster`, the
  cert-manager vs OpenShift service-ca webhook paths): [CLUSTERCTL.md](CLUSTERCTL.md).
---

## 3. Which project do I need?

This provider is the **day-2 worker plane**. Depending on your goal you may want
a sibling project instead — or in addition:

| Your goal | Use | Quick demo |
|---|---|---|
| Add Alibaba ECS **worker machines** to an existing CAPI/OpenShift management cluster | **This repo** (`openshift-capi-alicloud`) | `make demo` (above) |
| Install a **whole OpenShift cluster on Alibaba Cloud** end-to-end (VPC/SLB, control plane via Assisted/Agent-based installer, then this provider for workers) | [`alibaba-openshift`](https://github.com/SammZhu/alibaba-openshift) — the ansible automation | See its [E2E-RUNBOOK](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/E2E-RUNBOOK.md) |
| Provision **Alibaba Cloud block/file storage** (PV/PVC) via CSI | [`alibaba-cloud-csi-operator`](https://github.com/SammZhu/alibaba-cloud-csi-operator) | its own kind smoke |

Typical full-stack flow: `alibaba-openshift` installs the cluster and, as part of
its `site-post` step, deploys **this provider** (for workers) and the **CSI
operator** (for storage) onto it. If you're doing the whole thing, start at
`alibaba-openshift`; if you already have a cluster and just need workers, you're
in the right place.

## Platform release review

The full OpenShift installation selects both companion images and source commits
in [the platform lock](https://github.com/SammZhu/alibaba-openshift/blob/main/ansible/vars/images.yml).
Use the [combination guide](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/PLATFORM-VERSIONS.md)
before updating an existing installation. An independent tag does not promote a platform pair.

After a stable vX.Y.Z image build, CI uses the installation project's
`propose-component.yml` to open a draft against alibaba-openshift. Land that
playbook first. The optional ANSIBLE_REPO_TOKEN needs contents and pull requests
write there. Without it, use the manual candidate instructions in the guide.
Review both public and Apsara pins, retain any required downstream changes,
and record live acceptance before merging. Rebase and retest overlapping
proposals. Run `python3 hack/test-platform-release.py` at this repository root
to exercise the push and draft commands with local stand-ins.

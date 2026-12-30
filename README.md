# openshift-capi-alicloud

For AEVP source qualification see [candidate verification](docs/INTEGRATION-TESTS.md#aevp-candidate-verification).

**Worker trust boundary.** Reserve `capa-workers` for platform administrators.
Check namespace and cluster grants before storing bootstrap data. Deny tenant
access to Secrets, pod creation, CAPI writes and role delegation. Never copy
an installation or admin kubeconfig. Stop on an existing namespace until
ownership is verified. See [the migration and OLM checklist](docs/OPERATOR-BUNDLE.md).
The released v0.1.26 still uses a Secret informer. On a new source build
only, use [the named bootstrap reader](docs/OPERATOR-BUNDLE.md#bootstrap-secret-access).
OLM distribution remains on hold. Run `make verify-manifests` and
`python3 hack/test-worker-rbac.py` before changing the draft or direct RBAC.
Keep the Worker API client separate. The installer manages its expiry and rotation.

[Release v0.1.26](https://github.com/SammZhu/openshift-capi-alicloud/releases/tag/v0.1.26)
ships `quay.io/samzhu/openshift-capi-alicloud:v0.1.26` for Linux amd64 and
three clusterctl assets. Before upgrading, [audit unfinished ECS creates](docs/RESOURCE-IDENTITY.md).
OpenShift installations should use the reviewed Ansible combination.
Release proposals include the pushed linux/amd64 digest. CI runs envtest
and [installs the commit image with clusterctl on kind](docs/CLUSTERCTL.md#kind-smoke-verifies-this-install-path)
with zero workers. For a local check use `SMOKE_WORKERS=0 make test-clusterctl-smoke`
with the released image. Neither check validates live ECS operations.

Development builds record creation intent before contacting ECS and delay
finalization after an uncertain create. See [recovery](docs/RESOURCE-IDENTITY.md).
Run `go test -count=1 ./pkg/client -run TestLostCreateResponseReentry` from
the repository root to replay delayed UID visibility across one or three zones.
This uses simulated ECS replies and leaves the v0.1.26 release unchanged.
The published v0.1.26 image predates these changes.

A [Cluster API (CAPI)](https://cluster-api.sigs.k8s.io/) **infrastructure
provider for Alibaba Cloud**. It manages the lifecycle of Alibaba Cloud ECS
worker machines — create, scale, multi-AZ spread, health remediation, delete —
for a Cluster API management cluster, implementing the CAPI **v1beta2**
infrastructure contract.

It installs on any conformant Kubernetes management cluster via `clusterctl`, and
is also used in production for **OpenShift on Alibaba Cloud** (as the day-2 worker
plane on top of an externally-installed control plane).

> [!TIP]
> **New here? Run `make demo`.** It installs the provider on a throwaway local
> [kind](https://kind.sigs.k8s.io/) cluster and watches it reconcile in ~5
> minutes — **no Alibaba account, no ECS spend**. Then read
> **[docs/QUICKSTART.md](docs/QUICKSTART.md)** for real-cluster use and to figure
> out [which project you need](docs/QUICKSTART.md#3-which-project-do-i-need).

> [!IMPORTANT]
> **Unofficial, community-maintained project.** Not affiliated with, endorsed by,
> or supported by Alibaba Cloud, Red Hat, or OpenShift. "Alibaba Cloud" and
> "OpenShift" are trademarks of their respective owners and are used here only to
> describe the target platform. Licensed under Apache-2.0; provided as-is.

## Compatibility

| This provider | CAPI contract | CAPI library (go.mod) | Kubernetes (tested) | clusterctl |
|---|---|---|---|---|
| `v0.1.x` | `v1beta2` | `v1.12.11` | 1.31 – 1.33 | `v1.12.7` in CI |

Webhook serving certificates are issued by **cert-manager** on vanilla Kubernetes
(the `clusterctl` artifacts; `clusterctl init` installs cert-manager) or by
**OpenShift service-ca** on OpenShift (the Ansible deployment). Same controller
image and contract on both — see [docs/CLUSTERCTL.md](docs/CLUSTERCTL.md).

## Overview

This provider implements the CAPI Infrastructure contract for Alibaba Cloud.
The CRDs are served at API version `v1beta1` and carry the `v1beta2` contract
label (`cluster.x-k8s.io/v1beta2`):

| Resource | API group/version | Status |
|---|---|---|
| `AlibabaCloudCluster` | `infrastructure.cluster.x-k8s.io/v1beta1` | External-platform mode (adopts pre-created VPC/SLB) |
| `AlibabaCloudMachine` | `infrastructure.cluster.x-k8s.io/v1beta1` | Fully implemented |
| `AlibabaCloudMachineTemplate` | `infrastructure.cluster.x-k8s.io/v1beta1` | Fully implemented |
| `AlibabaCloudControlPlane` | `controlplane.cluster.x-k8s.io/v1beta1` | Externally-managed control plane (`mode: external`) |
| `AlibabaCloudClusterTemplate` | `infrastructure.cluster.x-k8s.io/v1beta1` | Spec only (no controller) |

### Scope / maturity

Alpha (`v0.1.x`). Production scope today is the **day-2 worker plane + externally-
managed control plane**: the control plane is installed out-of-band (e.g. OpenShift
Assisted/Agent-based installer, or any existing cluster) and this provider manages
worker `Machine`s against it. Greenfield full-cluster provisioning (CAPI creating
the control plane) is not implemented. Single-maintainer, best-effort support.

### Design: External Platform mode

The primary use case is an OpenShift cluster installed via
**Agent-based or Assisted Installer** into a VPC and SLB pre-created by the
[ROS templates](https://github.com/SammZhu/alibaba-openshift/tree/main/ros-templates)
in the companion `alibaba-openshift` repository.

In this mode:
- VPC and SLB already exist — the Cluster controller adopts them (no creation/deletion)
- CAPI manages **worker node lifecycle only**: scale out, scale in, health remediation
- Multi-AZ worker spreading is handled via `spec.failureDomains` in `AlibabaCloudCluster`

### Authentication (since v0.1.2)

The controller supports opt-in [projected OIDC and STS credentials](docs/OIDC.md)
in source builds. The released v0.1.26 image and the default Deployment
still use the existing Secret installation path. Run the offline check
from the source root with a populated Go module cache.

```sh
ansible-playbook -i localhost, ansible/verify-oidc.yml
```

For a local Linux amd64 image and a gated offline Trivy scan see [P2.6 candidate build](docs/OIDC-CANDIDATE.md). No image is published by this path.

Without OIDC settings the [legacy order](docs/RAM-POLICY.md) remains explicit
ECS role, RoleArn AssumeRole with a base key, static key, then ECS metadata
discovery. OIDC rejects mixed credentials. Inline Ignition remains the default. See [optional OIDC OSS offload](docs/OIDC.md#optional-ignition-offload-p24) for oversized data.

## Architecture

```
ROS template
  └─ Creates: VPC, VSwitches, SLBs, Security Groups, RAM Roles

OpenShift install (Agent-based)
  └─ Installs control-plane nodes into the ROS-created infrastructure

CAPI (this provider)
  └─ AlibabaCloudCluster ─ adopts existing VPC + SLB endpoint
  └─ MachineDeployment   ─ manages worker ECS instances
       └─ scale / health-check / multi-AZ spreading
```

## Components

### Machine Controller (`AlibabaCloudMachine`)

Fully implemented. Handles:
- **Bootstrap gate** (since v0.1.3): requeues with `WaitingForBootstrapData`
  until the owning `Machine` has `spec.bootstrap.dataSecretName` set (CAPI
  contract) — so a node is never booted without its ignition/cloud-init.
- **Create**: `RunInstances` with instance type, image, vswitch, security
  groups, RAM role, tags, and user-data resolved from
  `Machine.spec.bootstrap.dataSecretName` (CAPI standard) with a fallback to
  the legacy `AlibabaCloudMachine.spec.userDataSecret`.
- **Region**: resolved via `resolveRegion` — `spec.regionID` if set, else the
  owning cluster's `spec.region` (machine RegionID is optional).
- **providerID**: `alicloud://<region>.<instanceID>` (dot), matching the Alibaba
  CCM Node providerID exactly. Legacy slash IDs remain parseable for deletion.
- **ECS ownership in v0.1.26**. The controller persists the region, infrastructure
  cluster UID, available VPC ID and finalizer before provisioning. Adoption and
  deletion check the UID lookup against the individual ECS record.
- **Before scaling down**, follow the [upgrade and deletion guide](docs/RESOURCE-IDENTITY.md).
  Conflicting IDs or missing proof block release with `ECSDeletionBlocked`.
  Untagged legacy workers require an individual audit. Verify that the running
  controller has been upgraded to v0.1.26 before relying on these checks.
- **Status sync**: maps ECS instance status → CAPI Machine `Ready` condition,
  publishes node addresses.
- **Failure domain resolution**: reads `Machine.spec.failureDomain`, looks up
  `AlibabaCloudCluster.status.failureDomains` to find zone + vswitch ID
  automatically (multi-AZ).
- **Paused**: honours the `cluster.x-k8s.io/paused` annotation
  (`annotations.IsPaused`).

### Cluster Controller (`AlibabaCloudCluster`)

Implemented for the **External Platform** use case:
- **`reconcileVPC`**: copies `spec.vpcID → status.vpcID`; no VPC creation
- **`reconcileControlPlaneEndpoint`** (renamed from `reconcileSLB` in v0.1.3):
  mirrors the BYO `spec.controlPlaneEndpoint → status.controlPlaneEndpoint`.
  This provider does **not** provision an SLB — the api-int endpoint (NLB /
  PrivateZone) is created out-of-band by ROS and supplied via the spec.
- **Ready gate** (since v0.1.3): `status.ready` is only set `true` once
  `status.controlPlaneEndpoint.host != ""` (CAPI infra-cluster contract).
  While empty, the cluster stays not-ready with reason
  `ControlPlaneEndpointMissing` and requeues, rather than reporting a cluster
  downstream controllers cannot reach.
- **`reconcileFailureDomains`**: publishes `spec.failureDomains → status.failureDomains` for CAPI to use during Machine assignment
- **`deleteSLB`**: skips if `status.slbInstanceID == ""`  (never set in External Platform mode)
- **`deleteVPC`**: only called when `spec.vpcID == ""` (i.e. never in External Platform mode)
- **Paused**: honours the `cluster.x-k8s.io/paused` annotation.

> **Note**: Full VPC/SLB lifecycle management (create/delete) is not implemented.
> For the External Platform use case these stubs are complete and correct.

### CAPI contract conditions

The controllers surface standard CAPI status reasons so `clusterctl describe`
and downstream automation behave predictably:

| Reason | Set by | Meaning |
|---|---|---|
| `WaitingForBootstrapData` | Machine | Owning `Machine` has no `spec.bootstrap.dataSecretName` yet; no ECS created. |
| `ControlPlaneEndpointMissing` | Cluster | `spec/status.controlPlaneEndpoint` is empty (BYO endpoint not supplied). |
| `ControlPlaneEndpointError` / `VPCReconcileError` / `FailureDomainError` | Cluster | The corresponding reconcile step failed. |
| `AlibabaClientError` | Cluster / Machine | Could not build the Alibaba Cloud SDK client (see Authentication). |

## Prerequisites

- OpenShift cluster installed on Alibaba Cloud (Agent-based or Assisted Installer)
- CAPI CRDs installed on the cluster
- Alibaba Cloud credentials for the controller (see [Authentication](#authentication-since-v012)):
  for the default deployment use a Secret with a base key and role ARN, a static key, or an ECS role
  named through `ALIBABA_CLOUD_ECS_METADATA`. The principal needs
  `AliyunECSFullAccess` (or a scoped policy for
  RunInstances/StopInstance/DeleteInstance/DescribeInstances).
- RHCOS custom image imported into Alibaba Cloud as a custom image

## Quick Start

> **Start with [docs/QUICKSTART.md](docs/QUICKSTART.md)** — it walks you from a
> no-cloud `make demo` to real use, and points you to the right sibling project.
> For the full real-cluster walkthrough (Alibaba prerequisites, credentials,
> worker bootstrap data, verification, troubleshooting) see
> **[docs/GETTING-STARTED.md](docs/GETTING-STARTED.md)**. The steps below are the
> condensed version.

### 1. Install the provider

**Recommended — `clusterctl`** (works on any conformant Kubernetes management
cluster; installs cert-manager + CAPI core automatically):

```sh
# Tell clusterctl where to find this provider (released artifacts on GitHub):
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

See [docs/CLUSTERCTL.md](docs/CLUSTERCTL.md) for the local provider repository, generating a
worker pool with `clusterctl generate cluster`, and the hermetic kind smoke test.

**Manual reference for OpenShift**. Requires CAPI core, service-ca, the namespace and the verified Secret above.

```sh
kubectl apply -k config/default    # CRDs + RBAC + controller + webhooks (service-ca)
```

### 2. Prepare worker bootstrap data

Use a dedicated management namespace (the examples use `capa-workers`) and an unused
cluster name (`demo`). Prepare the existing
cluster's worker Ignition as described in [Getting started](docs/GETTING-STARTED.md).
Ensure CAPI has workload API access through the `demo-kubeconfig` Secret in that
namespace. Keep kubeconfig and bootstrap data out of Git. Skip creation if the
correct bootstrap Secret already exists.

```sh
kubectl create namespace capa-workers &&
kubectl -n capa-workers create secret generic caworkers-bootstrap --from-file=value=./worker-bootstrap.ign
```

### 3. Choose one topology and verify before applying

From the source checkout, select [one zone](examples/capi-machinedeployment.yaml)
or [three zones](examples/capi-machinedeployment-multiaz.yaml). Both define the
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

## AlibabaCloudMachineTemplate spec reference

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1beta1
kind: AlibabaCloudMachineTemplate
metadata:
  name: my-worker
  namespace: capa-workers
spec:
  template:
    spec:
      instanceType: ecs.c6.4xlarge     # required
      imageID: m-xxxx                  # optional when spec.bootImageID is set on the cluster
      regionID: cn-hangzhou            # optional, defaults to cluster region
      zoneID: cn-hangzhou-k            # optional; omit for multi-AZ failure domain
      vSwitchID: vsw-xxxx              # optional; omit for multi-AZ failure domain
      securityGroupIDs:
        - sg-xxxx                      # required; worker security group
      ramRoleName: my-cluster-node-ram-role  # worker RAM role if needed
      systemDisk:
        category: cloud_essd           # cloud_essd | cloud_efficiency | cloud_ssd
        size: 120                      # GiB example, size for the image and workload
      tags:
        - key: openshift-worker-pool
          value: demo-worker
      userDataSecret:
        name: caworkers-bootstrap         # optional/legacy fallback — Secret with key
                                       # "value" containing ignition JSON. Normally
                                       # CAPI supplies user-data via the owning
                                       # Machine's spec.bootstrap.dataSecretName, so
                                       # this can be omitted for MachineDeployment-
                                       # managed workers.
```

## Multi-AZ configuration

Set `spec.failureDomains` in `AlibabaCloudCluster` and omit `zoneID`/`vSwitchID`
from the `AlibabaCloudMachineTemplate`. Pin each deployment using
`spec.template.spec.failureDomain` matching one zoneID. The controller resolves
the corresponding vSwitch from the cluster.

```yaml
# In AlibabaCloudCluster:
spec:
  failureDomains:
    - zoneID: cn-hangzhou-h
      vSwitchID: vsw-aaa
    - zoneID: cn-hangzhou-i
      vSwitchID: vsw-bbb
    - zoneID: cn-hangzhou-k
      vSwitchID: vsw-ccc
```

See `examples/capi-machinedeployment-multiaz.yaml` for the full multi-AZ example.

## Documentation
| Doc | What |
|-----|------|
| [docs/GETTING-STARTED.md](docs/GETTING-STARTED.md) | **Start here** — end-to-end: prerequisites, install, credentials, worker bootstrap, create a pool, verify, troubleshooting. |
| [docs/CLUSTERCTL.md](docs/CLUSTERCTL.md) | Install via `clusterctl` (metadata / components / cluster-template) + the kind smoke. |
| [docs/OPERATOR-BUNDLE.md](docs/OPERATOR-BUNDLE.md) | OLM bundle (CSV / owned CRDs / webhookdefinitions) — community-operator prep. |
| [docs/RAM-POLICY.md](docs/RAM-POLICY.md) | Controller credential modes (OIDC / ECS RAM role / RoleArn AssumeRole / AccessKey) + minimal RAM policy. |
| [docs/INTEGRATION-TESTS.md](docs/INTEGRATION-TESTS.md) | envtest integration harness (`make test-integration`). |

> `config/` is the kustomize **SSOT** for the deployment manifests (CRDs + RBAC +
> controller + webhooks); ansible, the OLM bundle, and clusterctl all build from it.
> The day-2 operational guides (scale / autoscaler / multi-AZ / worker-join) live in
> the sibling `alibaba-openshift/docs/` — see its [docs index](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/README.md).

## Development

### Build

```sh
# Build local binary
make build

# Run tests
make test

# Build container image (requires podman or docker)
make image IMAGE=quay.io/myorg/openshift-capi-alicloud:dev
make push  IMAGE=quay.io/myorg/openshift-capi-alicloud:dev
```

### Regenerate CRDs and DeepCopy

```sh
make generate
```

### Project layout

```
api/v1beta1/          API types (AlibabaCloudCluster, AlibabaCloudMachine, ...)
cmd/                  Manager entrypoint
config/
  crd/bases/          Generated CRD YAML
  rbac/               RBAC manifests
  manager/            Controller Deployment manifest
examples/             Ready-to-use MachineDeployment examples
internal/controller/  Cluster + Machine reconcilers
pkg/client/           Alibaba Cloud SDK wrapper (ECS, VPC, SLB, RAM)
pkg/utils/            Ignition user-data helpers
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache License 2.0 — see [LICENSE](LICENSE).

Development builds require Go 1.26.12 or newer, as specified in go.mod.

See [platform release review](docs/GETTING-STARTED.md#platform-release-review) before changing the deployed combination.

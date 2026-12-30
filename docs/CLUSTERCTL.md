# Using this provider with clusterctl

The install steps below retain the released Secret workflow. For the opt-in source build see [OIDC offline validation](OIDC.md). Do not combine the two credential sources.

**Worker trust boundary.** Reserve `capa-workers` for platform administrators.
Check namespace and cluster grants before storing bootstrap data. Deny tenant
access to Secrets, pod creation, CAPI writes and role delegation. Never copy
an installation or admin kubeconfig. Stop on an existing namespace until
ownership is verified. See [the migration and OLM checklist](OPERATOR-BUNDLE.md).
The released v0.1.26 still uses a Secret informer. On a new source build
only, use [the named bootstrap reader](OPERATOR-BUNDLE.md#bootstrap-secret-access).
Keep the Worker API client separate. The installer manages its expiry and rotation.

This provider ships the three artifacts `clusterctl` needs:

| File | Role |
|------|------|
| `metadata.yaml` | release-series → CAPI API contract (`v1beta2`) |
| `infrastructure-components.yaml` | the deployable provider (CRDs + controller + RBAC + webhooks), generated |
| `templates/cluster-template.yaml` | parameterized day-2 worker pool for `clusterctl generate cluster` |

> Positioning: we are a **day-2 worker / externally-managed control plane** provider.
> `clusterctl` here installs the provider and generates worker-pool manifests; the
> OCP control plane itself is installed out-of-band (Assisted Installer + ROS). The
> primary supported install path remains the ansible flow (`site-post.yml`);
> clusterctl is the CAPI-native alternative entrypoint.

## 1. Generate the components

The CRD/RBAC/controller/webhook manifests come from this repo's kustomize SSOT.
There are two overlays over the same base:
- `config/clusterctl` — **the clusterctl/vanilla-Kubernetes overlay** (webhook cert
  via cert-manager). This is what the release artifacts use.
- `config/default` — the OpenShift overlay (webhook cert via service-ca), built by
  Phase 08 and mirrored by the OLM bundle.

Render the clusterctl artifacts (use `make release`, which selects `config/clusterctl`):

```
make release   # -> out/{infrastructure-components,metadata,cluster-template}.yaml
# bake a real controller image (clusterctl has no ansible sed step):
#   CAPA_IMAGE=quay.io/samzhu/openshift-capi-alicloud:v0.1.26 make release
# under the hood: CAPA_KUSTOMIZE_DIR=config/clusterctl hack/gen-clusterctl-components.sh
```

It runs `kubectl kustomize config/clusterctl` and stamps every object with
`cluster.x-k8s.io/provider: infrastructure-alibabacloud` so clusterctl can
track/move/delete the provider. On a `v*` tag, CI publishes these three files as
GitHub Release assets automatically (see `.github/workflows/ci.yaml`).

## 2. Local provider repository

Use the same absolute-path layout as the kind smoke test. From the checkout
root, stage the three artifacts in a fresh directory. This replaces only the
infrastructure provider source. The other providers, cert-manager and images
still need network access or a separately prepared mirror.

```sh
repo="$(mktemp -d)" &&
  version_dir="$repo/infrastructure-alibabacloud/v0.1.26" &&
  mkdir -p "$version_dir" &&
  cp out/infrastructure-components.yaml out/metadata.yaml out/cluster-template.yaml "$version_dir/" &&
  cat > "$repo/clusterctl.yaml" <<EOF
providers:
  - name: alibabacloud
    url: $version_dir/infrastructure-components.yaml
    type: InfrastructureProvider
EOF
```

## 3. Init + generate a worker pool

```sh
# Fresh management cluster. Verify the context and use clusterctl v1.12.7.
# CREDENTIALS_FILE is a protected local env file outside Git with
# ALIBABA_CLOUD_ACCESS_KEY_ID and ALIBABA_CLOUD_ACCESS_KEY_SECRET.
kubectl config current-context &&
  kubectl create namespace capa-system --dry-run=client -o yaml | kubectl apply -f - &&
  kubectl -n capa-system create secret generic alibaba-creds --from-env-file="${CREDENTIALS_FILE:?}" &&
  clusterctl init --core cluster-api:v1.12.7 --bootstrap kubeadm:v1.12.7 --control-plane kubeadm:v1.12.7 --config "$repo/clusterctl.yaml" --infrastructure alibabacloud:v0.1.26 &&
  kubectl -n capa-system rollout status deployment/capa-controller-manager --timeout=180s
```

The Deployment requires the Secret at startup. If it exists, stop and verify
its owner, account and credential mode. Skip only the Secret creation step
after verification. For an existing OpenShift installation use the original
Ansible flow instead of initializing another CAPI stack.

Prepare the [worker prerequisites](GETTING-STARTED.md) and set all required variables before generating billable workers.

```sh
# Generate a worker pool (variables below) and apply:
clusterctl generate cluster caworkers --config "$repo/clusterctl.yaml" --infrastructure alibabacloud:v0.1.26 \
  --target-namespace capa-workers --kubernetes-version v1.33.0 | kubectl apply -f -
```

### Template variables
Required: `CLUSTER_NAME`, `NAMESPACE`, `KUBERNETES_VERSION`, `ALIBABA_REGION`,
`ALIBABA_AZ`, `ALIBABA_VSWITCH_ID`, `ALIBABA_BOOT_IMAGE_ID`,
`ALIBABA_SECURITY_GROUP_ID`, `ALIBABA_RAM_ROLE_NAME`, `CONTROL_PLANE_ENDPOINT_HOST`,
`WORKER_BOOTSTRAP_SECRET`.
Defaulted: `CONTROL_PLANE_ENDPOINT_PORT=6443`, `ALIBABA_INSTANCE_TYPE=ecs.g7.xlarge`,
`WORKER_MACHINE_COUNT=1`.

`cluster-template.yaml` is the SINGLE-AZ form. For multi-AZ HA, add the AZ to
`AlibabaCloudCluster.spec.failureDomains` and add one MachineDeployment per AZ
(reusing the shared AlibabaCloudMachineTemplate, each with its own `failureDomain`)
— same shape as `alibaba-openshift/custom_manifests/capa-worker-machinedeployment.yaml`.
See [CAPA-DAY2-OPS](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/CAPA-DAY2-OPS.md).

## Kind smoke (verifies this install path)

`make test-clusterctl-smoke` (script: `hack/kind-smoke.sh`) exercises everything on
this page against a throwaway **kind** management cluster — hermetically, with **no
real Alibaba creds and no ECS provisioned**. It:

1. assembles the local provider repository (via `gen-clusterctl-components.sh` with a real
   pullable image baked in through `CAPA_IMAGE`),
2. creates the cluster, seeds the namespace and dummy Secret, then runs the pinned init command,
3. asserts the provider controller + webhooks come up (**install** path, G3-5),
4. `clusterctl generate cluster` renders the expected 6 objects and they are
   **admitted** by the webhooks,
5. the externally-managed `AlibabaCloudControlPlane` reconciles and CAPI core
   propagates `Cluster.status.initialization.controlPlaneInitialized=true`
   (**reconcile** smoke, G7-2 — needs no cloud creds),
6. the derived `AlibabaCloudMachine` reaches the Alibaba SDK and fails on the dummy
   creds without crashlooping (proves the path, not real provisioning).

CI uses kind v0.30.0, clusterctl and CAPI providers v1.12.7. Reproduce on Linux
amd64 with Docker, Go, kubectl and Python 3 with PyYAML from the repository root.
The local image stays in Docker and kind. Zero replicas skip the SDK assertion.
Downloads of tools, manifests and base images require network access.

```sh
CGO_ENABLED=0 go build -o bin/manager-linux-amd64 ./cmd/main.go
docker build -t localhost/capa:smoke .
CAPA_IMAGE=localhost/capa:smoke CAPA_LOAD_LOCAL=1 SMOKE_WORKERS=0 make test-clusterctl-smoke
```

The test isolates kubeconfig and refuses an existing cluster name. After a
release, check the candidate's `release_digest` against the linux/amd64 child
of the published index before approving the installer version lock.

Requires `kind` + `clusterctl` (v1.12.7 in CI) + a container
runtime (docker, else podman with `KIND_EXPERIMENTAL_PROVIDER=podman` and the
machine bumped to ≥4GiB). `KEEP_CLUSTER=1` leaves the cluster up for debugging.

Note the webhook TLS: the clusterctl artifacts are rendered from the
`config/clusterctl` overlay, whose webhook serving cert is issued by **cert-manager**
(`clusterctl init` installs cert-manager as a hard dependency; its cainjector fills
each webhook's `caBundle` from the bundled `Issuer` + `Certificate`). This is the
portable, vanilla-Kubernetes path — no OpenShift service-ca and nothing to
self-sign. OpenShift Phase 08 uses `config/default` with service-ca. The
[offline OLM draft](OPERATOR-BUNDLE.md#olm-classic-hold) omits that cert volume.

## Status / follow-up
- `metadata.yaml` + `cluster-template.yaml` are first-class in this repo.
- ✅ `config/` is now the single kustomize SSOT for the deployment manifests:
  `infrastructure-components.yaml` is generated from `config/clusterctl`, ansible
  (08-deploy-post-install) deploys `oc kustomize config/default`, and the OLM
  bundle CRDs mirror `config/crd/bases` (`make verify-manifests` enforces it).
  `make release` emits components + metadata + template into `out/`.
- ✅ Kind smoke implemented (`make test-clusterctl-smoke`, see above) — `clusterctl
  init` + external-CP reconcile both verified locally on kind off the config/ SSOT.

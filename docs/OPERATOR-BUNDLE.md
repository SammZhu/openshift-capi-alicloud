# Worker isolation and OLM distribution hold

The supported install path uses Kustomize or clusterctl. The v0.1.26 controller
still watches across namespaces. Do not pass the new flag to that image.
Before upgrading, inventory all CAPI objects, including pending deletions.

```sh
kubectl get clusters.cluster.x-k8s.io,alibabacloudmachines.infrastructure.cluster.x-k8s.io -A
kubectl get rolebindings -A
kubectl get clusterrolebindings
make verify-manifests
```

New source defaults to `--worker-namespace=capa-workers`. The cache and
namespaced reconcilers are restricted to one namespace. Node and CSR access
remain cluster-wide. An existing pool requires its original namespace
(e.g. explicit `--worker-namespace=default` on a **new build** only) until drained.
Do not move live objects or change their UID or namespace tags. If pools span
namespaces, stop before upgrading. Review cluster-wide RBAC separately.
The filter does not retract API grants or change serving CSR policy.

## OLM Classic hold

Keep the CSV offline. The build recipe is disabled. From the checkout root
with Python 3, PyYAML, Make and kubectl installed, run both CI checks.

```sh
make verify-manifests
python3 hack/test-worker-rbac.py
```

The first checks one CSV, five unique namespaced CRDs, their served versions,
the controller account and RBAC including name-restricted CSR approvals. The
draft omits direct-install Secret reads, deployment discovery and template
status access. It cannot substitute for the installed provider. The second
renders all three RBAC paths and checks binding subjects, aggregation and
bootstrap access. Stop on drift and review each change against the controller.
Do not add rules just to silence a failed comparison.
Before re-enabling
distribution, require a digest-pinned reviewed controller, a single trusted
worker namespace, scoped RBAC and live install/upgrade/uninstall tests.
For [RHSB-2026-022](https://access.redhat.com/security/vulnerabilities/RHSB-2026-022)
verify the OCP fix, OLMConfig role aggregation disablement, exceptions,
admin/edit/view rules and existing bindings in every target namespace.
A passing static check does not authorize publication.

## Layout

```
bundle/
  manifests/
    cluster-api-provider-alibabacloud.clusterserviceversion.yaml   # CSV
    infrastructure.cluster.x-k8s.io_alibabacloud{clusters,machines,*templates}.yaml
  metadata/annotations.yaml          # package, channels, com.redhat.openshift.versions
  tests/scorecard/config.yaml        # scorecard suite
bundle.Dockerfile.disabled           # reference only
```

- Package: `cluster-api-provider-alibabacloud`, channel `alpha`, version `0.1.22`.
- OCP range: `com.redhat.openshift.versions: v4.16-v4.20`.
- Install modes: `AllNamespaces` (cluster-scoped provider) + `OwnNamespace`.
- Owned CRDs: AlibabaCloud{Cluster,Machine,ClusterTemplate,MachineTemplate,ControlPlane}; `alm-examples` for each.
- The CSV `install` embeds the controller Deployment + clusterPermissions
  checked against `config/manager/deployment.yaml` and the subset of
  `config/rbac/` described above.
- `webhookdefinitions`: the 1 mutating + 2 validating webhooks (from
  `config/webhook/`); under OLM the **service-ca cert volume is removed** —
  OLM provisions the webhook Service + serving cert itself.

## Validate locally

```bash
operator-sdk bundle validate ./bundle \
  --select-optional suite=operatorframework \
  --select-optional name=community \
  --select-optional name=good-practices
# -> "All validation tests have completed successfully"
```

## On-cluster caveats to resolve before submitting (deferred)

These are **validation-time / P6-DIST.2-3** items, not fixable offline:

1. **Webhook cert path** — controller-runtime serves on `:9443` reading certs from
   `/tmp/k8s-webhook-server/serving-certs`. OLM injects its own cert volume; verify
   the mount path matches (or set `--webhook-cert-dir`). This is the cert-manager/
   OLM webhook decoupling tracked in P6-DIST.2.
2. **CAPI core dependency** — the operator requires Cluster API core CRDs
   (Cluster/Machine/MachineDeployment). OLM auto-resolution does NOT cover it (CAPI
   core is not an OperatorHub package), so document as a hard prerequisite rather
   than declaring `olm.gvk required` (a pre-existing CRD may not satisfy OLM's
   resolver and can wedge the subscription). P6-DIST.3.
3. **Alibaba cloud-controller-manager (CCM)** — a **runtime prerequisite**, NOT a
   code dependency. CAPA creates the ECS and the node joins, but the CCM is what
   removes the `node.cloudprovider.kubernetes.io/uninitialized` taint and sets the
   Node providerID/addresses/zone labels + Service load balancers. Without it,
   provisioned workers stay unschedulable and their Machines never reach Running.
   The CCM is a DaemonSet/Deployment (not an OLM operator) so OLM cannot install or
   gate on it — document it, and surface a runtime degraded condition when it is
   missing (see P3-CAPA.27). In the OpenShift-native path (P6-DIST.1/path 2) the CCM
   is managed by `cluster-cloud-controller-manager-operator` at the platform level.
4. **Credentials Secret** — the Deployment mounts `alibaba-creds` (`optional:false`);
   the operator's namespace must have it before the pod starts. Document in the CSV
   description / install notes.

## Image-hygiene audit (P6-DIST.0 item 5)

| Check | Status | Note |
|---|---|---|
| `runAsNonRoot` | ✅ | `Dockerfile`: distroless/static:nonroot, `USER 65532` |
| no `:latest` | ✅ | image pinned to `:v0.1.22` |
| resources requests/limits | ✅ | in the Deployment |
| liveness/readiness probes | ✅ | `/healthz` `/readyz` on `:9440` |
| leader election | ✅ | `--leader-elect=true` |
| UBI base image | ⚠️ | `Dockerfile` is distroless; `Dockerfile.rhel` is UBI/RHEL — use the RHEL build for certified (P6-DIST.4) |
| image by digest | ⚠️ | CSV uses a tag; pin `containerImage` + `relatedImages` to a digest (P6-DIST.4) |
| multi-arch (amd64+arm64) | ⚠️ | confirm CI buildx emits arm64 (P6-DIST.4) |

✅ = ready now · ⚠️ = deferred to P6-DIST.4 (certification readiness), publication remains blocked.

## Bootstrap Secret access

From a checkout of this branch, verify the manifests with
`python3 hack/test-worker-rbac.py` (kubectl and PyYAML). The current v0.1.26
release is unchanged. The compatibility ClusterRole in this checkout still
needs cluster-wide Secret get/list/watch for that image. The controller does
not need to write Secrets. Previously published artifacts retain their old
permissions. Do not apply the scoped role to the published image.

A new build reads a single Secret via the API reader without a Secret informer.
Both Machine bootstrap and legacy userDataSecret must match
`--bootstrap-secret=caworkers-bootstrap` in `--worker-namespace=capa-workers`.
Do not use a kubeconfig or provider credentials as user data. Use one trusted
bootstrap source per controller. Check existing pool and standalone references
before upgrading. For custom names change both flags, Role, RoleBinding and
pool references together. Dynamic per-machine Secret names are incompatible
with this static setup.

For an isolated source build with the default names, verify the existing
namespace, pool and Secret ownership. Once **all** replicas run the new build,
apply only RBAC from the repository root. The example assumes the standard
provider account in capa-system. Check the diff before applying. A diff exit
status of 1 indicates changes.

```sh
kubectl diff -k config/scoped
kubectl apply -k config/scoped
actor=system:serviceaccount:capa-system:capa-controller-manager
kubectl auth can-i get secret/caworkers-bootstrap -n capa-workers --as="$actor"
kubectl auth can-i get secret/caworkers-kubeconfig -n capa-workers --as="$actor"
kubectl auth can-i list secrets -A --as="$actor"
```

Expect yes, no, no. Check unrelated bindings if either denial fails. Reapplying
the compatibility manifests restores the wider read grant. Before rolling back
to v0.1.26, restore the reviewed compatibility RBAC with
`kubectl apply -k config/rbac`. The separate CAPI core controller still needs
its workload kubeconfig. Only the installer rotates that token. Do not grant
the infrastructure provider TokenRequest permissions.

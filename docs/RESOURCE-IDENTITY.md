# ECS ownership, upgrade and deletion

The v0.1.26 controller adds the deletion checks described here. For an upgrade
from v0.1.25 or earlier, complete the inventory below before deploying the
new controller through the original installation method. For OpenShift,
use the [matching Ansible combination](https://github.com/SammZhu/alibaba-openshift/blob/main/docs/PLATFORM-VERSIONS.md).
Confirm the running controller image and rollout before scaling down.
Do not replace machines to upgrade the controller.

## Before an upgrade or scale-down

Use the intended management cluster context. These commands are read-only.

```sh
kubectl get alibabacloudclusters -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,UID:.metadata.uid,REGION:.spec.region,VPC:.spec.vpcID
kubectl get alibabacloudmachines -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,UID:.metadata.uid,ID:.status.instanceID,PROVIDER:.spec.providerID,REGION:.spec.regionID,SWITCH:.spec.vSwitchID
```

Resolve pending legacy creates with both handles missing before resuming the
cluster. Pause new scaling and remediation during investigation. A display
name cannot identify a previous instance. Reconcile cloud inventory and
creation records first. Never copy UID tags from a same-name object.

On a normal reconcile the provider persists its finalizer, region and the
`infrastructure.cluster.x-k8s.io/alicloud-cluster-uid` annotation, plus
`infrastructure.cluster.x-k8s.io/alicloud-vpc` when available. Check these
against the **AlibabaCloudCluster** before removing parents. The admission
webhook prevents changing an established binding. For pre-upgrade workers
without a binding, deletion can still resolve the referenced infrastructure
from the CAPI Cluster label and reference while the parents exist.

## Interrupted creates on the development branch

Before the first create the controller persists the machine UID in
`infrastructure.cluster.x-k8s.io/alicloud-create-attempt`. The annotation
records intent, including attempts interrupted before the SDK call. Retries
use that UID as the client token. Never set these annotations on templates.

During deletion without either instance handle, `ECSDiscoveryPending` keeps
the finalizer for at least two minutes after the first complete empty UID
lookup. The controller polls every 30 seconds. Restarting preserves the
window. Query errors reset it. A delayed match must pass the full ownership
checks and its ID is saved for subsequent checks. Numbered queries require
the requested page and complete counts. Continuation tokens or ambiguous
results block progress. Check the API response and permissions before retrying.

The delay is a precaution, not a guarantee about cloud visibility. Audit the
original UID against ECS creation records and billing after a lost response,
especially for pre-upgrade attempts without the marker. This change is not
in v0.1.26.

## Investigate blocked deletion

Inspect the Ready condition and the individual instance in the correct account.
A deletion request cannot be cancelled. Pausing normal reconcile does not stop
an already requested deletion. Never strip the finalizer.

```sh
kubectl -n "${NS:?}" get alibabacloudmachine "${MACHINE:?}" -o yaml
```

Check the region and recorded instance ID against both dot and slash forms of
`spec.providerID`. When both handles exist they must agree. Inspect ECS by ID
and by `k8s.io/cluster-api-machine-uid` equal to the AlibabaCloudMachine UID.
There must be a single live match, with matching `k8s.io/cluster-api-cluster-uid`,
`k8s.io/cluster-api-namespace`, region and configured network IDs. A UID-only
orphan goes through the same detail check. A failed query, duplicate, mismatch
or missing evidence leaves the finalizer and reports `ECSDeletionBlocked`.
Restore API access or correct the independently verified records, then wait
for retry. After termination both lookups must clear before finalization.

For an audited **legacy** ECS with none of the three identity tags, normal
management requires both concordant handles, the original VPC and vSwitch.
Only after checking the cloud creation history, owner, account, network, both
handles and absence of a UID match may an administrator set the individual
AlibabaCloudMachine annotation
`infrastructure.cluster.x-k8s.io/verified-legacy-ecs` to
`<AlibabaCloudMachine UID>/<ECS instance ID>`. This explicitly authorizes
release on deletion, including any already pending deletion. Never put the
annotation on a template. Partial tags, a different UID, absent network proof
or conflicting handles cannot be overridden. Leave uncertain cases blocked.

## Offline checks

```sh
go test ./pkg/client ./internal/controller ./internal/webhook/v1beta1
```

The tests exercise conflicting handles, duplicate and incomplete responses,
foreign networks and identities, legacy approvals, lost writes and orphan
recovery. The optional `make test-integration` uses envtest and simulated ECS.
For live acceptance use two isolated worker pools, verify all tags and IDs
before scale-down and verify the second pool retains its original instances.

### Retry after a lost create reply

From the repository root run `go test -count=1 ./pkg/client -run TestLostCreateResponseReentry`.
This exercises one and three zones with numbered public and private response
fixtures. A fresh SDK client first sees an empty UID index and retries with the
same machine UID as ClientToken. Once visible, the matching instance is
verified by ID and network before reuse. A mismatched vSwitch stops adoption.

The fake service models token retention. It cannot prove gateway idempotency
or how long a cloud keeps a reservation. During a prolonged outage pause
provisioning, audit by the original UID and account, and check for duplicates
before resuming. Recreating the Machine changes the token. Never retry by
removing the identity annotations or finalizer.

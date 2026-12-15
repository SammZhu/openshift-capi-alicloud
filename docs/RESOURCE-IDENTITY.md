# ECS resource identity and upgrade operations

The provider identifies an ECS by `k8s.io/cluster-api-machine-uid`, the immutable
AlibabaCloudMachine UID. Cluster UID and namespace are also recorded as tags.
Names and `kubernetes.io/cluster/<name>` are descriptive, not ownership proof.
User tags cannot replace controller identity. Duplicate UID matches fail closed,
including matches on different result pages: no first-match adoption or deletion.

## Existing clusters

Upgrade the controller using your existing deployment method; the companion
Ansible `site-post.yml` is the OpenShift entry point. Do not delete/recreate
Machine objects as an upgrade technique. Existing instances with recorded
`status.instanceID` or `spec.providerID` keep their normal management path.

Before upgrading, resolve any in-flight legacy creates that lost BOTH instance
handles: a name-only ECS is deliberately not auto-adopted by the new controller.
Verify the instance's region, VPC, cluster and Machine against cloud records;
then restore the correct recorded handle through the normal recovery procedure.
Never copy a UID tag onto an instance based only on its name. If a legacy create
is still pending with no recorded handle, pause its owning Cluster while you
perform that audit; otherwise a retry can create a replacement for an untagged
legacy instance. New instances always receive the UID tag at creation.

Deletion scans for lost-write orphans by UID even if the CAPI Machine and
AlibabaCloudMachine have different names. An ambiguous UID query retains the
finalizer and reports an error; investigate the cloud objects rather than
removing the finalizer. Do not automatically adopt a legacy instance by name.

## Regression checks

`go test ./pkg/client ./internal/controller ./internal/webhook/v1beta1` covers
same-name objects in distinct namespaces, object recreation with a new UID,
paginated ambiguous matches, reserved tags and orphan deletion by UID. These
checks use fake cloud responses and create no ECS. For live acceptance, use two
small worker pools in separate namespaces, verify their UID tags, scale each
independently, and verify that deleting one leaves the other's ECS untouched.

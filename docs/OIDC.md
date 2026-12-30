# CAPA workload identity (P2.6 source build)

This is an offline integration candidate. The default manifest, v0.1.26 image,
OLM bundle, installer and existing Secret remain unchanged. Do not use the
sample with an older image or an operator that will revert the patch.

See [P2.6 candidate build and offline scan](OIDC-CANDIDATE.md) for the reviewed artifact required by Phase 08.

## Offline acceptance

Run from the checkout with Ansible, the Go version in go.mod and modules already cached.

```sh
ansible-playbook -i localhost, ansible/verify-oidc.yml
```

The playbook checks the stock Secret and the optional [strategic merge
patch](oidc/manager.patch.yaml), then runs named Go tests with module downloads
disabled. It neither deploys the patch nor reads a real projected token.
The tests merge against the actual Deployment, sign an ECS request using
the SDK, simulate STS responses and file replacement, and verify a single
refresh for 16 concurrent signers. They also exercise missing tokens,
incomplete responses, mixed modes, redaction and legacy precedence.
This does not validate live RAM conditions, networking or node bootstrap.

## Configuration contract

For a future authorized rollout, start with a digest-pinned build of this
source and a reviewed CAPA-only identity plan from alibaba-openshift. Review
the merged Deployment offline. Replace all synthetic identifiers. The patch
clears the stock manager envFrom list, so check for unrelated imports before
merging. Keep the webhook certificate mount and normal Kubernetes API token.
The separate read-only projected volume uses sts.aliyuncs.com as audience.
Mount the directory, never a subPath, so kubelet can replace the token.

| Controller variable | Input |
| --- | --- |
| ALIBABA_CLOUD_ROLE_ARN | CAPA controller role from the plan. Never the worker node role |
| ALIBABA_CLOUD_OIDC_PROVIDER_ARN | Provider in the same 16-digit account |
| ALIBABA_CLOUD_OIDC_TOKEN_FILE | /var/run/oidc/token |
| ALIBABA_CLOUD_STS_ENDPOINT | Map the plan's sts_endpoint separately, e.g. sts.cn-wulanchabu.aliyuncs.com. China regional public or sts-vpc hostname only, no URL scheme |
| ALIBABA_CLOUD_ROLE_SESSION_NAME | Optional, defaults to capa-controller |
| ALIBABA_CLOUD_ROLE_SESSION_EXPIRATION | Optional, 900–3600 seconds, defaults to 3600 |

Bind the trusted provider and sts:AssumeRole to the exact issuer, audience
and subject system:serviceaccount:capa-system:capa-controller-manager.
Keep permissions separate from trust. Review worker-v2 for the selected
machine namespace and instance types. This client adds no RAM permissions.
The OSS bucket hosting issuer metadata is unrelated to Ignition storage.

Presence of either OIDC variable (provider or token file), even empty,
selects OIDC. Invalid configuration fails startup. Remove legacy keys,
explicit metadata role and private-cloud overrides. With both OIDC variables
absent the [existing resolver](RAM-POLICY.md) is unchanged.

## Runtime and recovery

On first signature the controller reads the projected token and sends an
unsigned HTTPS POST to [AssumeRoleWithOIDC](https://help.aliyun.com/zh/ram/developer-reference/api-sts-2015-04-01-assumerolewithoidc).
The SDK CredentialsProvider implementation uses a bounded POST with a 15 s
timeout, no redirect replay and sanitized errors. ECS, VPC, SLB and Resource
Manager clients share an in-memory cache per process. The first request
within three minutes of STS expiry refreshes under a lock and reopens the
token file. Idle replicas do not refresh. Failure stops signing and the next
request retries. There is no AK, metadata or stale-credential fallback.
Keep SDK HTTP tracing disabled and never collect JWTs, signed URLs or session credentials.

## Optional Ignition offload (P2.4)

Inline Ignition still uses the base64 threshold (default 16384 bytes).
Legacy OSS continues using the AccessKey environment and its one-hour
default. For OIDC use a P2.4 image and the reviewed worker-v2 plan
from alibaba-openshift (docs/OIDC-P2.md). The sample patch remains inline
by default. Set these extra manager environment variables from the plan
only when offload is needed.

| Variable | Example (synthetic) |
| --- | --- |
| CAPA_IGNITION_BUCKET | ocp-ignition-22222222-2222-2222-2222-222222222222 |
| CAPA_IGNITION_REGION | cn-wulanchabu |
| CAPA_IGNITION_PREFIX | capi-ignition/demo/capa-workers/ |

The bucket suffix is AlibabaCloudCluster.metadata.uid. Use its name and
the machine namespace in the prefix, including the final slash.
Set AlibabaCloudCluster.spec.ignitionStorage.ossBucket to this dedicated
private bucket and expirySeconds to 1800. Leave ossEndpoint empty.
Both the manager and booting node must reach the regional internal HTTPS
endpoint. Other endpoints, mismatched status references and out-of-prefix
keys are rejected. Restrict edits to Cluster, Machine and bootstrap Secrets.
Keep normal Kubernetes API token projection separate.

The controller reuses the STS cache for OSS V4 PUT, signed GET and DELETE.
A zero expiry requests 1800 seconds in OIDC mode, overriding the legacy
3600-second default described in the CRD. Explicit TTL must be 60–3299
seconds and leave **more than five minutes** before session expiry. Short
STS sessions require shorter URLs. Before upload and again before signing,
the provider refreshes if the remaining lifetime cannot cover TTL plus
300 seconds. An insufficient fresh session fails closed. For the normal
one-hour session and 30-minute URL this threshold is 35 minutes.

The signed URL contains a temporary security token. Treat the entire
Ignition pointer and ECS user-data as secrets. Never collect them in
logs or events. The node verifies the existing SHA-512 digest. Refresh
cannot extend a [previously signed URL](https://help.aliyun.com/zh/oss/user-guide/how-to-obtain-the-url-of-a-single-object-or-the-urls-of-multiple-objects/).
If the node misses its window, investigate boot delay and use a reviewed
Machine replacement. Reconcile retries use the same deterministic key.
Keep the dedicated one-day prefix rule after revocation to handle failed
uploads, interrupted creates and best-effort delete failures. Drain old
references before changing the bucket, scope or credential mode.

The Ansible check also runs real OSS SDK signing with an in-memory HTTP
transport, tests refresh across upload, wrong destinations, failure
redaction and deletion. No live OSS, ECS or node boot has been verified.

## Rollout and recovery

Before rollout preserve the old image and Pod template plus its Secret.
Validate webhook readiness, a permitted read, denial for another SA,
rotation across sessions and a full inline worker lifecycle in isolation.
On failure stop new provisioning and restore the entire prior template
and image together. Verify controller readiness and reconcile state before
resuming. Revoke dedicated trust only after all consumers stop. Account
for unexpired sessions and never remove a shared issuer or provider.

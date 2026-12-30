# CAPA workload identity (P2.3 source build)

This is an offline integration candidate. The default manifest, v0.1.26 image,
OLM bundle, installer and existing Secret remain unchanged. Do not use the
sample with an older image or an operator that will revert the patch.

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

Inline Ignition uses the existing base64 user-data threshold (default 16384
bytes). Oversized payloads need a separate OSS workflow. OIDC blocks that
upload and delete path before accessing legacy keys. Drain outstanding
offloads and check lifecycle cleanup before switching. A future adapter
needs scoped object access and a download window within the remaining STS
lifetime. Refresh cannot extend a [previously signed URL](https://help.aliyun.com/zh/oss/user-guide/how-to-obtain-the-url-of-a-single-object-or-the-urls-of-multiple-objects/).

Before rollout preserve the old image and Pod template plus its Secret.
Validate webhook readiness, a permitted read, denial for another SA,
rotation across sessions and a full inline worker lifecycle in isolation.
On failure stop new provisioning and restore the entire prior template
and image together. Verify controller readiness and reconcile state before
resuming. Revoke dedicated trust only after all consumers stop. Account
for unexpired sessions and never remove a shared issuer or provider.

# P2.6 · Local CAPA OIDC candidate

This optional Ansible entry point never logs in to a registry, pushes an image,
updates a release pin, or contacts a cluster. The existing Makefile, Dockerfile,
Secret install and release workflows remain independent. Use a separate Linux
amd64 deployment target for this candidate. A local layout does not establish
that an image is available to the cluster.

## Prepare the isolated builder

Use the exact reviewed commit in a clean checkout with origin set to the
SammZhu/openshift-capi-alicloud GitHub repository (canonical HTTPS or SSH
URL ending in .git). Use Python 3.11+, ansible-core 2.18, tar, Git, the Go
toolchain in go.mod and a prepopulated module cache. Disable untrusted Go,
Git and Ansible overrides. Review the code and build environment before
executing playbooks. Run the source tests first, from the repository root.

```bash
ansible-playbook -i localhost, ansible/verify-candidate.yml -e "expected_source=${REVIEWED_COMMIT:?}"
ansible-playbook -i localhost, ansible/verify-oidc.yml
python3 -B ansible/test_oci.py
```

Create a protected input YAML outside the checkout. The placeholders below
describe required inputs. Obtain digests independently, using lowercase hex
without a prefix. All paths must be absolute. The parent must already exist.
Use an approved public PEM CA bundle, never a kubeconfig, client key, private
CA or a credentials directory. Never use the output as the source of approval.

```yaml
expected_source: "<reviewed 40-character commit>"
candidate_parent: /secure/builds
candidate_ca: /secure/inputs/public-ca.pem
candidate_ca_sha256: "<64 hex>"
candidate_trivy: /secure/tools/trivy
candidate_trivy_sha256: "<64 hex for the installed executable>"
candidate_cache: /secure/trivy-cache
candidate_db_sha256: "<64 hex for db/trivy.db>"
```

The last four inputs are required for scan mode. Provision the verified
[Trivy database](https://trivy.dev/docs/latest/guide/configuration/db/) and its
matching db/metadata.json in advance. Keep both immutable during the scan.
This path was exercised with Trivy 0.77.0. Do not load untrusted plugins
or use an unreviewed mirror. Keep untrusted writers out of all input paths.

## Build and scan

Set INPUT to the reviewed YAML. Each invocation allocates a new private
directory. Use the second command to produce deployable evidence.

```bash
ansible-playbook -i localhost, ansible/build-oidc.yml -e "@${INPUT:?}" -e candidate_mode=build
ansible-playbook -i localhost, ansible/build-oidc.yml -e "@${INPUT:?}" -e candidate_mode=scan
```

The build exports only the pinned commit, verifies the local Go modules
and cross-compiles a static manager with network module resolution disabled.
The [OCI image](https://github.com/opencontainers/image-spec/blob/main/image-layout.md)
uses one layer with /manager and a public CA bundle, Linux amd64, UID/GID
65532 and no shell. The source revision is embedded in the image labels.
The SHA256 of the manifest identifies the image. The index, compressed layer,
executable and scan report each have different digests.

- build.json and image/ alone cannot pass the deployment gate.
- The [local image scan](https://trivy.dev/docs/latest/target/container_image/)
  checks vulnerabilities and secrets with in-memory result caching and
  disabled updates. Errors, missing manager dependency coverage, a config
  digest mismatch, stale inputs, secret findings, suppressed findings or
  UNKNOWN, HIGH or CRITICAL vulnerabilities stop approval. LOW and MEDIUM
  vulnerabilities do not block this candidate policy.
- Raw scanner results are private and removed in the Ansible always block.
  After a hard interruption treat any leftover output as sensitive.
- Only the successful scan path writes candidate.json. Review the build
  source, public CA, scanner and database hashes and record its exact SHA256
  through a trusted, separate review channel. This is a pinned local build
  record. It does not provide a publisher signature or an independent
  attestation of builder integrity.

Retain only image/ and candidate.json for the operator. Keep the lock outside
that directory. Do not commit binaries, raw reports or credential material.
Use the [operator verification and Phase 08 guide](https://github.com/SammZhu/alibaba-openshift/blob/1f430f3ac4afe1b0d1b2d155f0ac80b79ca737dd/docs/OIDC-CANDIDATE.md).
A separate release review is required before any distribution or live rollout.

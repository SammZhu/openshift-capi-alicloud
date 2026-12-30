"""Encode exactly one linux/amd64 manager and a reviewed PEM trust bundle."""
import gzip
import hashlib
import io
import json
from pathlib import Path
import re
import ssl
import sys
import tarfile

SOURCE = "https://github.com/SammZhu/openshift-capi-alicloud"
REPO = "quay.io/samzhu/openshift-capi-alicloud"
OCI = "application/vnd.oci.image."


def sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def encode(obj):
    return json.dumps(obj, sort_keys=True, separators=(",", ":")).encode()


def pack(root, binary, ca, ca_sha, revision):
    if not re.fullmatch("[0-9a-f]{40}", revision) or sha(ca) != "sha256:" + ca_sha:
        raise ValueError("unverified input")
    if binary[:6] != b"\x7fELF\x02\x01" or binary[18:20] != b"\x3e\x00":
        raise ValueError("expected ELF64 amd64")
    certs = re.findall(b"-----BEGIN CERTIFICATE-----[a-zA-Z0-9+/=\\s]+-----END CERTIFICATE-----", ca)
    if not certs or b"PRIVATE KEY" in ca:
        raise ValueError("expected a public CA bundle")
    pem = b"\n".join(certs) + b"\n"
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.load_verify_locations(cadata=pem.decode("ascii"))
    if not ctx.get_ca_certs():
        raise ValueError("missing CA")
    blobs = root / "blobs/sha256"
    blobs.mkdir(parents=True)

    def blob(kind, data):
        digest = sha(data)
        (blobs / digest[7:]).write_bytes(data)
        return dict(mediaType=OCI + kind, digest=digest, size=len(data))

    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as tar:
        for name, data, mode in (("manager", binary, 0o555), ("etc/ssl/certs/ca-certificates.crt", pem, 0o444)):
            info = tarfile.TarInfo(name)
            info.mode, info.size = mode, len(data)
            tar.addfile(info, io.BytesIO(data))
    raw = buf.getvalue()
    layer = blob("layer.v1.tar+gzip", gzip.compress(raw, compresslevel=6, mtime=0))
    labels = {"org.opencontainers.image.source": SOURCE, "org.opencontainers.image.revision": revision,
              "io.openshift.capa.manager": sha(binary), "io.openshift.capa.ca": sha(pem)}
    config = blob("config.v1+json", encode(dict(
        architecture="amd64", os="linux", rootfs=dict(type="layers", diff_ids=[sha(raw)]),
        config=dict(User="65532:65532", Entrypoint=["/manager"], WorkingDir="/", Labels=labels))))
    manifest = blob("manifest.v1+json", encode(dict(schemaVersion=2, mediaType=OCI + "manifest.v1+json",
                                                  config=config, layers=[layer])))
    (root / "oci-layout").write_bytes(encode({"imageLayoutVersion": "1.0.0"}))
    (root / "index.json").write_bytes(encode(dict(schemaVersion=2, manifests=[manifest])))
    return dict(schema="capa-oidc/v1", source=SOURCE, revision=revision, repository=REPO,
                platform="linux/amd64", digest=manifest["digest"], config=config["digest"],
                layer=layer["digest"], manager=sha(binary), ca=sha(pem), ca_input="sha256:" + ca_sha)


if __name__ == "__main__":
    out, exe, cert, checksum, commit = sys.argv[1:]
    print(json.dumps(pack(Path(out), Path(exe).read_bytes(), Path(cert).read_bytes(), checksum, commit)))

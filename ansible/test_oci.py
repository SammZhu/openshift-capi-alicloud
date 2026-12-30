"""Offline image contract and scanner rejection tests. No external scanner or daemon."""
from datetime import datetime, timedelta, timezone
from pathlib import Path
import json
import tempfile
import unittest

from ansible.errors import AnsibleFilterError
from filter_plugins.candidate_scan import scan
from oci_image import pack, sha


class Candidate(unittest.TestCase):
    def test_pack(self):
        ca = Path("/etc/ssl/certs/ca-certificates.crt")
        if not ca.exists():
            ca = Path("/etc/ssl/cert.pem")
        pem = ca.read_bytes()
        exe = b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            def build(name, revision, data=pem):
                return pack(root / name, exe, data, sha(pem)[7:], revision)
            first = build("one", "a"*40)
            self.assertEqual(first, build("two", "a"*40))
            self.assertNotEqual(first["digest"], build("three", "b"*40)["digest"])
            with self.assertRaises(ValueError):
                build("other", "a"*40, pem+b"extra")
            for blob in (root / "one/blobs/sha256").iterdir():
                self.assertEqual(blob.name, sha(blob.read_bytes())[7:])
            index = json.loads((root / "one/index.json").read_bytes())
            self.assertEqual(first["digest"], index["manifests"][0]["digest"])

    def test_scan(self):
        now = datetime.now(timezone.utc)
        result = dict(Type="gobinary", Target="manager", Packages=[dict(Name="github.com/aliyun/alibaba-cloud-sdk-go")])
        report = dict(SchemaVersion=2, CreatedAt=now.isoformat(), ArtifactType="container_image",
                      Metadata=dict(ImageID="config"), Results=[result])
        image = dict(config="config")
        self.assertTrue(scan(report, image))
        for change in (dict(Metadata=dict(ImageID="foreign")), dict(Results=[]),
                       dict(CreatedAt=(now-timedelta(hours=73)).isoformat()),
                       dict(Results=[dict(result, Packages=[])]), dict(Results=[result, dict(Secrets=[{}])])):
            with self.assertRaises(AnsibleFilterError):
                scan({**report, **change}, image)
        for severity in ["HIGH", "CRITICAL", "UNKNOWN", ""]:
            with self.assertRaises(AnsibleFilterError):
                scan(dict(report, Results=[dict(result, Vulnerabilities=[dict(Severity=severity)])]), image)


if __name__ == "__main__":
    unittest.main()

"""Fail closed on missing Go coverage or untrusted scan results."""
from datetime import datetime, timezone
from ansible.errors import AnsibleFilterError


def recent(timestamp):
    when = datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
    return 0 <= (datetime.now(timezone.utc) - when).total_seconds() <= 72 * 3600


def scan(report, image):
    if (report.get("SchemaVersion") != 2 or report.get("ArtifactType") != "container_image"
            or report["Metadata"]["ImageID"] != image["config"] or not recent(report["CreatedAt"])):
        raise AnsibleFilterError("Unexpected scan target, format or age")
    covered = False
    for result in report["Results"]:
        if (result.get("Secrets") or result.get("ModifiedFindings") or any(
                v.get("Severity") not in ("LOW", "MEDIUM") for v in result.get("Vulnerabilities", []))):
            raise AnsibleFilterError("Blocked findings")
        if (result.get("Type") == "gobinary" and result["Target"] in ("manager", "/manager")
                and any(p["Name"] == "github.com/aliyun/alibaba-cloud-sdk-go" for p in result["Packages"])):
            covered = True
    if not covered:
        raise AnsibleFilterError("Missing controller dependency inventory")
    return True


class FilterModule:
    def filters(self):
        return {"candidate_scan": scan, "candidate_recent": recent}

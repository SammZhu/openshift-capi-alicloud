"""Repository guard. The draft must never become a distribution by accident."""
from pathlib import Path
import yaml

root = Path(__file__).resolve().parents[1]
manifests = root / "bundle/manifests"
expected = {"alibabacloudcontrolplanes.controlplane.cluster.x-k8s.io"}
expected.update("alibabacloud" + resource + ".infrastructure.cluster.x-k8s.io"
                for resource in ("clusters", "machines", "clustertemplates", "machinetemplates"))


def check(docs):
    owned = set()
    crds = set()
    for obj in docs:
        meta = obj["metadata"]
        if any("aggregate-to-" in key for key in meta.get("labels", {})):
            raise ValueError("role aggregation label")
        if obj["kind"] == "CustomResourceDefinition":
            if obj["spec"]["scope"] != "Namespaced":
                raise ValueError("unexpected cluster scope")
            crds.add(meta["name"])
        elif obj["kind"] == "ClusterServiceVersion":
            if owned:
                raise ValueError("duplicate CSV")
            spec = obj["spec"]
            owned = {entry["name"] for entry in spec["customresourcedefinitions"]["owned"]}
            install = spec["install"]["spec"]
            for grant in install.get("permissions", []) + install.get("clusterPermissions", []):
                for rule in grant["rules"]:
                    if "secrets" in rule.get("resources", []):
                        raise ValueError("no cluster-wide Secret access in draft")
                    if any("*" in v for values in rule.values() for v in values):
                        raise ValueError("wildcard grant")
        else:
            raise ValueError("unexpected bundle resource")
    if owned != expected or crds != expected:
        raise ValueError("owned CRD set drift")


if (root / "bundle.Dockerfile").exists():
    raise SystemExit("OLM distribution blocked pending security review")
docs = [d for path in manifests.glob("*.yaml") for d in yaml.safe_load_all(path.read_text())]
check(docs)
for bad in ({"metadata": {"labels": {"rbac.authorization.k8s.io/aggregate-to-edit": "true"}}},
            {"metadata": {}, "kind": "CustomResourceDefinition", "spec": {"scope": "Cluster"}},
            {"metadata": {}, "kind": "ClusterRoleBinding"}):
    try:
        check(docs + [bad])
    except ValueError:
        continue
    raise SystemExit("unsafe bundle accepted")
print("OLM draft only, five namespaced owned CRDs")

"""Check the rendered compatibility and direct-reader RBAC without an API server."""
import subprocess
import yaml


def render(k):
    return list(yaml.safe_load_all(subprocess.check_output(["kubectl", "kustomize", "config/"+k])))


def grants(objects, kind):
    return [r for o in objects if o["kind"] == kind for r in o["rules"]
            if set(r.get("apiGroups", [])) & {"", "*"} and set(r["resources"]) & {"secrets", "*"}]


for overlay in ("clusterctl", "default"):
    rule, = grants(render(overlay), "ClusterRole")
    assert set(rule["verbs"]) == {"get", "list", "watch"}
scoped = render("scoped")
assert not grants(scoped, "ClusterRole")
assert grants(scoped, "Role") == [dict(apiGroups=[""], resources=["secrets"],
                                      verbs=["get"], resourceNames=["caworkers-bootstrap"])]
role, = [o for o in scoped if o["kind"] == "Role"]
binding, = [o for o in scoped if o["kind"] == "RoleBinding"]
assert role["metadata"]["namespace"] == binding["metadata"]["namespace"] == "capa-workers"
assert binding["roleRef"]["kind"] == "Role" and binding["roleRef"]["name"] == role["metadata"]["name"]
assert binding["subjects"] == [dict(kind="ServiceAccount", name="capa-controller-manager", namespace="capa-system")]
print("Worker bootstrap read boundary OK")

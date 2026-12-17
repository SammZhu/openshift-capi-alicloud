"""Check the rendered compatibility and direct-reader RBAC without an API server."""
import subprocess
import yaml


def render(k):
    return list(yaml.safe_load_all(subprocess.check_output(["kubectl", "kustomize", "config/"+k])))


def grants(objects, kind):
    return [r for o in objects if o["kind"] == kind for r in o["rules"]
            if set(r.get("apiGroups", [])) & {"", "*"} and set(r["resources"]) & {"secrets", "*"}]


def validate_bindings(objects):
    role, = [o for o in objects if o["kind"] == "ClusterRole"]
    binding, = [o for o in objects if o["kind"] == "ClusterRoleBinding"]
    assert binding["roleRef"] == dict(apiGroup="rbac.authorization.k8s.io", kind="ClusterRole",
                                      name=role["metadata"]["name"])
    assert binding["subjects"] == [dict(kind="ServiceAccount", name="capa-controller-manager", namespace="capa-system")]
    for obj in objects:
        if obj["kind"] in {"ClusterRole", "Role"}:
            assert "aggregationRule" not in obj
            assert not any("aggregate-to-" in k for k in obj["metadata"].get("labels", {}))
    for r in role["rules"]:
        assert not (set(r["verbs"]) & {"*", "bind", "escalate", "impersonate"})
        assert not (set(r["resources"]) & {"*", "serviceaccounts/token", "roles", "rolebindings",
                                         "clusterroles", "clusterrolebindings"})


for overlay in ("clusterctl", "default"):
    objects = render(overlay)
    validate_bindings(objects)
    assert not [o for o in objects if o["kind"] in {"Role", "RoleBinding"}]
    rule, = grants(objects, "ClusterRole")
    assert set(rule["verbs"]) == {"get", "list", "watch"}
scoped = render("scoped")
validate_bindings(scoped)
assert not grants(scoped, "ClusterRole")
assert grants(scoped, "Role") == [dict(apiGroups=[""], resources=["secrets"],
                                      verbs=["get"], resourceNames=["caworkers-bootstrap"])]
role, = [o for o in scoped if o["kind"] == "Role"]
binding, = [o for o in scoped if o["kind"] == "RoleBinding"]
assert role["metadata"]["namespace"] == binding["metadata"]["namespace"] == "capa-workers"
assert binding["roleRef"]["kind"] == "Role" and binding["roleRef"]["name"] == role["metadata"]["name"]
assert binding["subjects"] == [dict(kind="ServiceAccount", name="capa-controller-manager", namespace="capa-system")]
print("Worker bootstrap read boundary OK")

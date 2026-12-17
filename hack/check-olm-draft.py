"""Offline distribution hold. No API or registry access."""
from copy import deepcopy
from pathlib import Path

import yaml

root = Path(__file__).resolve().parents[1]
manifests = root / "bundle/manifests"
account = "capa-controller-manager"
expected = {"alibabacloudcontrolplanes.controlplane.cluster.x-k8s.io"}
expected.update("alibabacloud" + resource + ".infrastructure.cluster.x-k8s.io"
                for resource in ("clusters", "machines", "clustertemplates", "machinetemplates"))


def require(condition, message):
    if not condition:
        raise ValueError(message)


def grants(rules):
    result = set()
    for rule in rules:
        require(set(rule) <= {"apiGroups", "resources", "verbs", "resourceNames"}, "unexpected rule field")
        for key in ("apiGroups", "resources", "verbs"):
            require(isinstance(rule[key], list) and rule[key], "empty grant")
        names = rule.get("resourceNames", [None])
        require(isinstance(names, list) and names, "empty name constraint")
        for values in rule.values():
            require(all(isinstance(v, str) and "*" not in v for v in values), "wildcard or malformed grant")
        for group in rule["apiGroups"]:
            for resource in rule["resources"]:
                for verb in rule["verbs"]:
                    for name in names:
                        result.add((group, resource, verb, name))
    return result


def check(docs):
    crds, versions = {}, []
    for obj in docs:
        meta = obj["metadata"]
        require(not any("aggregate-to-" in key for key in meta.get("labels", {})), "aggregation label")
        if obj["kind"] == "CustomResourceDefinition":
            spec = obj["spec"]
            name = meta["name"]
            require(obj["apiVersion"] == "apiextensions.k8s.io/v1" and spec["scope"] == "Namespaced"
                    and name == spec["names"]["plural"] + "." + spec["group"]
                    and name not in crds, "duplicate or unexpected CRD")
            crds[name] = (spec["names"]["kind"], [v["name"] for v in spec["versions"] if v["served"]])
        elif obj["kind"] == "ClusterServiceVersion":
            versions.append(obj)
        else:
            raise ValueError("unexpected bundle resource")
    require(len(versions) == 1 and set(crds) == expected, "expected one CSV and five distinct CRDs")
    csv = versions[0]
    spec = csv["spec"]
    require(csv["apiVersion"] == "operators.coreos.com/v1alpha1" and
            csv["metadata"]["name"] == "cluster-api-provider-alibabacloud.v" + spec["version"],
            "wrong package or version")
    owned = spec["customresourcedefinitions"]["owned"]
    require(len(owned) == len(expected) and {e["name"] for e in owned} == expected, "owned CRD set drift")
    for entry in owned:
        kind, served = crds[entry["name"]]
        require(entry["kind"] == kind and entry["version"] in served, "unserved or mismatched CSV API")
    install = spec["install"]["spec"]
    require(spec["install"]["strategy"] == "deployment" and not install.get("permissions") and
            len(install["deployments"]) == len(install["clusterPermissions"]) == 1, "unexpected install scope")
    grant = install["clusterPermissions"][0]
    pod = install["deployments"][0]["spec"]["template"]["spec"]
    require(grant["serviceAccountName"] == pod["serviceAccountName"] == account, "unexpected manager account")
    # The draft deliberately omits Secret reads, deployment discovery and template status.
    direct = yaml.safe_load((root / "config/rbac/role.yaml").read_text())
    allowed = {g for g in grants(direct["rules"])
               if g[1] not in {"secrets", "deployments", "alibabacloudmachinetemplates/status"}}
    actual = grants(grant["rules"])
    require(actual == allowed, "draft RBAC differs from the reviewed direct-install subset")
    require(not any(resource.split("/")[0] in {"secrets", "serviceaccounts", "roles", "rolebindings",
                    "clusterroles", "clusterrolebindings"} or verb in {"impersonate", "bind", "escalate"}
                    for _, resource, verb, _ in actual), "unexpected credential or delegation grant")


def negative_tests(docs):
    csv = next(d for d in docs if d["kind"] == "ClusterServiceVersion")
    crd = next(d for d in docs if d["kind"] == "CustomResourceDefinition")
    for extra in (csv, crd, {"metadata": {}, "kind": "ClusterRoleBinding"}):
        rejected(docs + [extra])
    for mutation in ("label", "scope", "owner", "version", "identity", "secret", "signers",
                     "wildcard", "token", "binding", "permissions", "delegation"):
        changed = deepcopy(docs)
        spec = changed[docs.index(csv)]["spec"]
        install = spec["install"]["spec"]
        grant = install["clusterPermissions"][0]
        if mutation == "label":
            changed[0]["metadata"]["labels"] = {"rbac.authorization.k8s.io/aggregate-to-edit": "true"}
        elif mutation == "scope":
            changed[docs.index(crd)]["spec"]["scope"] = "Cluster"
        elif mutation == "owner":
            spec["customresourcedefinitions"]["owned"] *= 2
        elif mutation == "version":
            spec["customresourcedefinitions"]["owned"][0]["version"] = "not-served"
        elif mutation == "identity":
            grant["serviceAccountName"] = "other"
        elif mutation == "signers":
            next(r for r in grant["rules"] if "signers" in r["resources"]).pop("resourceNames")
        elif mutation == "permissions":
            install["permissions"] = [grant]
        else:
            resource = dict(secret="secrets", token="serviceaccounts/token", binding="clusterrolebindings",
                            wildcard="*", delegation="users")[mutation]
            grant["rules"].append(dict(apiGroups=[""], resources=[resource],
                                       verbs=["impersonate" if mutation == "delegation" else "create"]))
        rejected(changed)


def rejected(docs):
    try:
        check(docs)
    except ValueError:
        return
    raise AssertionError("unsafe OLM draft accepted")


if __name__ == "__main__":
    require(not (root / "bundle.Dockerfile").exists(), "OLM distribution blocked pending security review")
    documents = []
    for path in manifests.iterdir():
        require(path.is_file() and not path.is_symlink() and path.suffix in {".yaml", ".yml", ".json"},
                "unexpected bundle input")
        documents.extend(yaml.safe_load_all(path.read_text()))
    check(documents)
    negative_tests(documents)
    print("OLM draft only, five namespaced owned CRDs and reviewed RBAC")

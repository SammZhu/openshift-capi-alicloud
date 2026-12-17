//go:build integration

package controller

import (
	"io"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Use the same CRDs as the controllers and reject unknown fields instead of
// letting the API server silently prune old references or remediation rules.
func TestWorkerExamples(t *testing.T) {
	for suffix, count := range map[string]int{"": 1, "-multiaz": 3} {
		t.Run("workers"+suffix, func(t *testing.T) {
			file := "capi-machinedeployment" + suffix + ".yaml"
			data, err := os.ReadFile("../../examples/" + file)
			if err != nil {
				t.Fatal(err)
			}
			ns := freshNamespace(t)
			dec := yaml.NewYAMLOrJSONDecoder(strings.NewReader(strings.ReplaceAll(string(data), "FILL_IN_CONTROL_PLANE_ENDPOINT_HOST", "api.example.com")), 4096)
			zones, pools := map[string]bool{}, map[string]bool{}
			kinds := map[string]int{}
			for {
				o := &unstructured.Unstructured{}
				if err := dec.Decode(o); err == io.EOF {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				if len(o.Object) == 0 {
					continue
				}
				if o.GetNamespace() != "capa-workers" {
					t.Fatalf("%s namespace mismatch", o.GetName())
				}
				o.SetNamespace(ns)
				if err := k8sClient.Create(reconcileCtx(), o, &client.CreateOptions{FieldValidation: metav1.FieldValidationStrict, DryRun: []string{metav1.DryRunAll}}); err != nil {
					t.Fatalf("%s: %v", o.GetKind(), err)
				}
				kinds[o.GetKind()]++
				switch o.GetKind() {
				case "AlibabaCloudCluster":
					domains, _, _ := unstructured.NestedSlice(o.Object, "spec", "failureDomains")
					for _, d := range domains {
						zones[d.(map[string]interface{})["zoneID"].(string)] = true
					}
				case "MachineDeployment":
					fd, _, _ := unstructured.NestedString(o.Object, "spec", "template", "spec", "failureDomain")
					bootstrap, _, _ := unstructured.NestedString(o.Object, "spec", "template", "spec", "bootstrap", "dataSecretName")
					pool, _, _ := unstructured.NestedString(o.Object, "spec", "selector", "matchLabels", "pool")
					labels, _, _ := unstructured.NestedStringMap(o.Object, "spec", "template", "metadata", "labels")
					if !zones[fd] || pools[o.GetName()] || bootstrap != "my-worker-bootstrap" || pool != o.GetName() || labels["pool"] != pool || labels["worker-set"] != "demo" {
						t.Fatalf("invalid pool %s (%s)", o.GetName(), fd)
					}
					pools[o.GetName()] = true
					delete(zones, fd)
				}
			}
			for _, kind := range []string{"AlibabaCloudCluster", "AlibabaCloudControlPlane", "Cluster", "AlibabaCloudMachineTemplate", "MachineHealthCheck"} {
				if kinds[kind] != 1 {
					t.Fatalf("expected one %s", kind)
				}
			}
			if len(zones) != 0 || len(pools) != count || !pools["demo-workers-a"] {
				t.Fatal("expected one deployment per zone")
			}
			for _, path := range []string{"../../README.md", "../../docs/QUICKSTART.md"} {
				doc, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, command := range []string{
					"examples/" + file,
					"cp examples/capi-machinedeployment.yaml my-workers.yaml",
					"kubectl -n capa-workers create secret generic my-worker-bootstrap --from-file=value=./worker-bootstrap.ign",
					"kubectl apply --dry-run=server --validate=strict -f my-workers.yaml",
					"kubectl -n capa-workers scale machinedeployments.cluster.x-k8s.io demo-workers-a --replicas=2",
				} {
					if !strings.Contains(string(doc), command) {
						t.Fatalf("stale worker instructions in %s: missing %s", path, command)
					}
				}
			}
		})
	}
}

func TestReadmeMachineTemplate(t *testing.T) {
	doc, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, tail, ok := strings.Cut(string(doc), "## AlibabaCloudMachineTemplate spec reference")
	if !ok {
		t.Fatal("missing template section")
	}
	_, tail, ok = strings.Cut(tail, "```yaml\n")
	if !ok {
		t.Fatal("missing YAML")
	}
	snippet, _, ok := strings.Cut(tail, "```")
	if !ok {
		t.Fatal("unclosed YAML")
	}
	obj := &unstructured.Unstructured{}
	if err := yaml.NewYAMLOrJSONDecoder(strings.NewReader(snippet), 4096).Decode(obj); err != nil {
		t.Fatal(err)
	}
	if obj.GetKind() != "AlibabaCloudMachineTemplate" {
		t.Fatal("unexpected reference kind")
	}
	obj.SetNamespace(freshNamespace(t))
	if err := k8sClient.Create(reconcileCtx(), obj, &client.CreateOptions{FieldValidation: metav1.FieldValidationStrict, DryRun: []string{metav1.DryRunAll}}); err != nil {
		t.Fatal(err)
	}
}

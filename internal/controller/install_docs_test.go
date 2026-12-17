package controller

import (
	"os"
	"strings"
	"testing"
)

func TestInstallGuideMatchesKind(t *testing.T) {
	const pins = "clusterctl init --core cluster-api:v1.12.7 --bootstrap kubeadm:v1.12.7 --control-plane kubeadm:v1.12.7"
	for _, file := range []string{"README.md", "docs/GETTING-STARTED.md", "docs/QUICKSTART.md", "docs/CLUSTERCTL.md", "hack/kind-smoke.sh"} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, step := range []string{"kubectl create namespace ", "create secret generic alibaba-creds", pins, "rollout status"} {
			_, after, ok := strings.Cut(s, step)
			if !ok {
				t.Fatalf("%s: missing or out of order: %s", file, step)
			}
			s = after
		}
	}
}

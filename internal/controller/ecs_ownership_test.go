package controller

import (
	"context"
	"fmt"
	infra "github.com/SammZhu/openshift-capi-alicloud/api/v1beta1"
	cloud "github.com/SammZhu/openshift-capi-alicloud/pkg/client"
	"github.com/SammZhu/openshift-capi-alicloud/pkg/client/fake"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"testing"
	"time"
)

func bindTestOwner(m *infra.AlibabaCloudMachine) {
	if m.UID == "" {
		m.UID = "uid"
	}
	m.Annotations = map[string]string{ownerUID: "cluster", ownerVPC: "vpc-a"}
	m.Spec.VSwitchID = "vsw-a"
}

func ownedInstance(id, state string) *cloud.InstanceDescription {
	return &cloud.InstanceDescription{InstanceID: id, Status: state, Region: "cn-hangzhou", VPC: "vpc-a", VSwitch: "vsw-a",
		Tags: map[string]string{cloud.MachineUIDTagKey: "uid", cloud.ClusterUIDTagKey: "cluster", cloud.MachineNamespaceTagKey: "default"}}
}

func foundID(id string) func(string, string, string) (string, error) {
	return func(_, _, _ string) (string, error) { return id, nil }
}

func TestDeletionProof(t *testing.T) {
	for _, tc := range []string{"different-id", "different-region", "invalid-provider", "wrong-id-response", "wrong-tag-query", "missing-tag-match", "ambiguous", "wrong-region", "wrong-vpc", "wrong-vswitch", "wrong-namespace", "wrong-machine", "wrong-cluster", "partial", "untagged", "stale-approval", "legacy", "orphan-foreign", "lookup-race", "no-binding", "no-finalizer", "ok"} {
		t.Run(tc, func(t *testing.T) {
			m := machineWithInstance("i-good")
			m.Spec.ProviderID = ptr("alicloud://cn-hangzhou/i-good")
			i := ownedInstance("i-good", "Running")
			deleted := ""
			c := &fake.FakeClient{FindInstanceByTagFn: foundID("i-good"),
				DescribeInstanceByIDFn: func(string) (*cloud.InstanceDescription, error) { return i, nil },
				DeleteECSInstanceFn: func(id string, force bool) error {
					if deleted != "" || !force {
						t.Fatal("unexpected delete")
					}
					deleted = id
					return nil
				}}
			switch tc {
			case "different-id":
				m.Spec.ProviderID = ptr("alicloud://cn-hangzhou.i-other")
			case "different-region":
				m.Spec.ProviderID = ptr("alicloud://cn-other.i-good")
			case "invalid-provider":
				m.Spec.ProviderID = ptr("other://cn-hangzhou/i-good")
			case "wrong-id-response":
				i.InstanceID = "i-bad"
			case "wrong-tag-query":
				c.FindInstanceByTagFn = foundID("i-bad")
			case "missing-tag-match":
				c.FindInstanceByTagFn = foundID("")
			case "ambiguous":
				c.FindInstanceByTagFn = func(_, _, _ string) (string, error) { return "", fmt.Errorf("ambiguous") }
			case "wrong-region":
				i.Region = "cn-other"
			case "wrong-vpc":
				i.VPC = "other"
			case "wrong-vswitch":
				i.VSwitch = "other"
			case "wrong-namespace":
				i.Tags[cloud.MachineNamespaceTagKey] = "other"
			case "wrong-machine":
				i.Tags[cloud.MachineUIDTagKey] = "other"
			case "wrong-cluster":
				i.Tags[cloud.ClusterUIDTagKey] = "other"
			case "partial", "untagged", "legacy", "stale-approval":
				c.FindInstanceByTagFn = foundID("")
				i.Tags = map[string]string{}
				if tc != "untagged" {
					m.Annotations[legacyApproval] = "uid/i-good"
				}
				if tc == "partial" {
					i.Tags[cloud.ClusterUIDTagKey] = "cluster"
				}
				if tc == "stale-approval" {
					m.Annotations[legacyApproval] = "old/i-good"
				}
			case "orphan-foreign":
				m.Spec.ProviderID = nil
				m.Status.InstanceID = nil
				i.Tags[cloud.ClusterUIDTagKey] = "foreign"
			case "lookup-race":
				i = nil
			case "no-binding":
				m.Annotations = nil
			case "no-finalizer":
				m.Finalizers = nil
			}
			r := &AlibabaCloudMachineReconciler{AlibabaCloudClientBuilder: fakeBuilder(c)}
			result, err := r.reconcileDelete(context.Background(), m)
			if tc == "no-finalizer" {
				if deleted != "" || err != nil {
					t.Fatal(deleted, err)
				}
				return
			}
			if !controllerutil.ContainsFinalizer(m, infra.MachineFinalizer) {
				t.Fatal("premature release")
			}
			if tc == "legacy" || tc == "ok" {
				if err != nil || deleted != "i-good" || result.RequeueAfter == 0 {
					t.Fatal(err, deleted, result)
				}
			} else if err == nil || deleted != "" || len(m.Status.Conditions) != 1 || m.Status.Conditions[0].Reason != "ECSDeletionBlocked" {
				t.Fatal(err, deleted, m.Status.Conditions)
			}
		})
	}
}

func TestPersistIdentityBeforeCreate(t *testing.T) {
	m := machineWithInstance("i-test")
	m.Status.InstanceID = nil
	m.Finalizers = nil
	m.Annotations = nil
	m.Spec.RegionID = ""
	c := &infra.AlibabaCloudCluster{}
	c.UID = "cluster"
	c.Spec.Region = "cn-test"
	c.Spec.VpcID = "vpc-a"
	if changed, err := prepareIdentity(m, c); !changed || err != nil || m.Spec.RegionID != "cn-test" || m.Annotations[ownerUID] != "cluster" || !controllerutil.ContainsFinalizer(m, infra.MachineFinalizer) {
		t.Fatal(m, err)
	}
	if changed, err := prepareIdentity(m, c); changed || err != nil {
		t.Fatal(err)
	}
	c.UID = "recreated"
	if _, err := prepareIdentity(m, c); err == nil {
		t.Fatal("accepted replacement cluster")
	}
}

func TestDelayedAbsenceAcrossRestarts(t *testing.T) {
	m := machineWithInstance("i-old")
	m.Status.InstanceID = nil
	m.Annotations[infra.CreateAttemptAnnotation] = string(m.UID)
	stamp := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	m.DeletionTimestamp = &stamp
	fc := &fake.FakeClient{FindInstanceByTagFn: foundID("")}
	check := func(wantErr, waiting bool) {
		t.Helper()
		r := &AlibabaCloudMachineReconciler{AlibabaCloudClientBuilder: fakeBuilder(fc)}
		result, err := r.reconcileDelete(context.Background(), m)
		if (err != nil) != wantErr || (result.RequeueAfter > 0) != waiting || controllerutil.ContainsFinalizer(m, infra.MachineFinalizer) != (wantErr || waiting) {
			t.Fatal(result, err, m.Annotations)
		}
		m = m.DeepCopy()
	}
	check(false, true)
	check(false, true)
	m.Annotations[emptySince] = time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339Nano)
	fc.FindInstanceByTagFn = func(_, _, _ string) (string, error) { return "", fmt.Errorf("partial page") }
	check(true, false)
	fc.FindInstanceByTagFn = foundID("")
	check(false, true)
	m.Annotations[emptySince] = time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339Nano)
	check(false, false)
}

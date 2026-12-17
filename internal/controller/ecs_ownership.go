package controller

import (
	"context"
	"fmt"
	"regexp"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infra "github.com/SammZhu/openshift-capi-alicloud/api/v1beta1"
	cloud "github.com/SammZhu/openshift-capi-alicloud/pkg/client"
)

const (
	emptySince     = "infrastructure.cluster.x-k8s.io/alicloud-first-empty"
	discoveryGrace = 2 * time.Minute
	ownerUID       = infra.ClusterUIDAnnotation
	ownerVPC       = infra.VPCAnnotation
	legacyApproval = "infrastructure.cluster.x-k8s.io/verified-legacy-ecs"
)

var (
	providerPattern = regexp.MustCompile(`^alicloud://([A-Za-z0-9_-]+)[./](i-[A-Za-z0-9-]+)$`)
	instancePattern = regexp.MustCompile(`^i-[A-Za-z0-9-]+$`)
)

func recordedInstance(m *infra.AlibabaCloudMachine) (string, error) {
	id := ptrStr(m.Status.InstanceID)
	if m.Status.InstanceID != nil && !instancePattern.MatchString(id) {
		return "", fmt.Errorf("invalid status.instanceID")
	}
	if m.Spec.ProviderID != nil {
		parts := providerPattern.FindStringSubmatch(*m.Spec.ProviderID)
		if parts == nil || (m.Spec.RegionID != "" && parts[1] != m.Spec.RegionID) || (id != "" && parts[2] != id) {
			return "", fmt.Errorf("invalid or conflicting providerID, region or instanceID")
		}
		id = parts[2]
	}
	return id, nil
}

func clusterVPC(c *infra.AlibabaCloudCluster) string {
	if c.Spec.VpcID != "" {
		return c.Spec.VpcID
	}
	return c.Status.VpcID
}

func expectedIdentity(m *infra.AlibabaCloudMachine, region string) cloud.ECSIdentity {
	return cloud.ECSIdentity{MachineUID: string(m.UID), ClusterUID: m.Annotations[ownerUID], Namespace: m.Namespace, Region: region, VPC: m.Annotations[ownerVPC], VSwitch: m.Spec.VSwitchID}
}

// Make delete independent of parent lifetime. Never rebind a previously
// recorded machine to a replacement infrastructure cluster of the same name.
func prepareIdentity(m *infra.AlibabaCloudMachine, c *infra.AlibabaCloudCluster) (bool, error) {
	if m.UID == "" || c.UID == "" || resolveRegion(m, c) == "" {
		return false, fmt.Errorf("missing machine UID, cluster UID or region")
	}
	if m.Spec.RegionID != "" && c.Spec.Region != "" && m.Spec.RegionID != c.Spec.Region {
		return false, fmt.Errorf("cluster and machine regions differ")
	}
	if c.Spec.VpcID != "" && c.Status.VpcID != "" && c.Spec.VpcID != c.Status.VpcID {
		return false, fmt.Errorf("cluster VPC conflict")
	}
	if _, err := recordedInstance(m); err != nil {
		return false, err
	}
	if m.Annotations == nil {
		m.Annotations = map[string]string{}
	}
	values := map[string]string{ownerUID: string(c.UID), ownerVPC: clusterVPC(c)}
	for key, value := range values {
		if old := m.Annotations[key]; old != "" && old != value {
			return false, fmt.Errorf("cluster identity changed at %s", key)
		}
	}
	changed := controllerutil.AddFinalizer(m, infra.MachineFinalizer)
	if m.Spec.RegionID == "" {
		m.Spec.RegionID = c.Spec.Region
		changed = true
	}
	for key, value := range values {
		if value != "" && m.Annotations[key] == "" {
			m.Annotations[key] = value
			changed = true
		}
	}
	return changed, nil
}

// A pre-upgrade machine may be deleted before its first normal reconcile.
// Resolve its infrastructure UID via the CAPI ref, never via a cloud tag.
func (r *AlibabaCloudMachineReconciler) deletionIdentity(ctx context.Context, m *infra.AlibabaCloudMachine, region string) (cloud.ECSIdentity, error) {
	e := expectedIdentity(m, region)
	if e.ClusterUID != "" {
		return e, nil
	}
	name := m.Labels[clusterv1.ClusterNameLabel]
	if name == "" || r.Client == nil {
		return e, fmt.Errorf("no recorded infrastructure cluster identity")
	}
	c := &clusterv1.Cluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: name}, c); err != nil {
		return e, err
	}
	ref := c.Spec.InfrastructureRef
	if ref.APIGroup != infra.GroupVersion.Group || ref.Kind != "AlibabaCloudCluster" || ref.Name == "" {
		return e, fmt.Errorf("invalid cluster infrastructure reference")
	}
	ac := &infra.AlibabaCloudCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: ref.Name}, ac); err != nil {
		return e, err
	}
	if ac.Spec.Region != region || ac.UID == "" || (e.VPC != "" && e.VPC != clusterVPC(ac)) {
		return e, fmt.Errorf("inconsistent infrastructure cluster")
	}
	e.ClusterUID = string(ac.UID)
	e.VPC = clusterVPC(ac)
	return e, nil
}

func (r *AlibabaCloudMachineReconciler) reconcileDelete(ctx context.Context, m *infra.AlibabaCloudMachine) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(m, infra.MachineFinalizer) {
		return ctrl.Result{}, nil
	}
	result, err := r.releaseOwned(ctx, m)
	if err != nil {
		delete(m.Annotations, emptySince)
		m.Status.Ready = false
		conditions.Set(m, metav1.Condition{Type: clusterv1.ReadyCondition, Status: metav1.ConditionFalse, Reason: "ECSDeletionBlocked", Message: err.Error()})
	}
	return result, err
}

func (r *AlibabaCloudMachineReconciler) releaseOwned(ctx context.Context, m *infra.AlibabaCloudMachine) (ctrl.Result, error) {
	id, err := recordedInstance(m)
	if err != nil {
		return ctrl.Result{}, err
	}
	attempt := m.Annotations[infra.CreateAttemptAnnotation]
	if attempt != "" && attempt != string(m.UID) {
		return ctrl.Result{}, fmt.Errorf("ECS creation record does not match machine UID")
	}
	region, err := regionFromMachine(m)
	if err != nil {
		if id == "" && m.Annotations[ownerUID] == "" && attempt == "" {
			controllerutil.RemoveFinalizer(m, infra.MachineFinalizer)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if m.UID == "" || m.Namespace == "" {
		return ctrl.Result{}, fmt.Errorf("missing infrastructure machine identity")
	}
	c, err := r.AlibabaCloudClientBuilder(r.Client, region)
	if err != nil {
		return ctrl.Result{}, err
	}
	tagged, err := c.FindInstanceByTag(region, cloud.MachineUIDTagKey, string(m.UID))
	if err != nil {
		return ctrl.Result{}, err
	}
	if tagged != "" && (!instancePattern.MatchString(tagged) || (id != "" && id != tagged)) {
		return ctrl.Result{}, fmt.Errorf("UID lookup %q conflicts with recorded ECS %q", tagged, id)
	}
	if id == "" {
		id = tagged
	}
	var i *cloud.InstanceDescription
	if id != "" {
		i, err = c.DescribeInstanceByID(id)
		if err != nil {
			return ctrl.Result{}, err
		}
	}
	if i == nil {
		if tagged != "" {
			return ctrl.Result{}, fmt.Errorf("UID match %s missing from ID lookup", tagged)
		}
		// A successful RunInstances can lose its response before either
		// handle is persisted. Start the grace period on the first complete
		// negative lookup during deletion, even if the create is old.
		if id == "" && attempt != "" && !confirmedAbsent(m, time.Now()) {
			m.Status.Ready = false
			conditions.Set(m, metav1.Condition{Type: clusterv1.ReadyCondition, Status: metav1.ConditionFalse, Reason: "ECSDiscoveryPending", Message: "Waiting for a second complete UID lookup after the visibility grace period"})
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		r.cleanupOffloadedIgnition(ctx, c, region, m)
		controllerutil.RemoveFinalizer(m, infra.MachineFinalizer)
		return ctrl.Result{}, nil
	}
	e, err := r.deletionIdentity(ctx, m, region)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Never accept partial identity or a blanket approval for legacy instances.
	legacy := tagged == "" && !i.HasIdentity() && m.Status.InstanceID != nil && m.Spec.ProviderID != nil &&
		m.Annotations[legacyApproval] == string(m.UID)+"/"+id
	if tagged != id && !legacy {
		return ctrl.Result{}, fmt.Errorf("ECS %s lacks unique machine UID match", id)
	}
	if err := e.Check(i, id, legacy); err != nil {
		return ctrl.Result{}, err
	}
	// Preserve a recovered ID so a subsequent tag-index miss alone cannot release the finalizer.
	m.Status.InstanceID = &id
	delete(m.Annotations, emptySince)
	state := infra.InstanceState(i.Status)
	m.Status.InstanceState = &state
	conditions.Set(m, metav1.Condition{Type: clusterv1.ReadyCondition, Status: metav1.ConditionFalse, Reason: "Deleting", Message: fmt.Sprintf("waiting for ECS %s termination", id)})
	switch state {
	case infra.InstanceStateStopping, infra.InstanceStateDeleted:
	case infra.InstanceStateRunning, infra.InstanceStateStopped, infra.InstanceStatePending, infra.InstanceStateStarting:
		if err := c.DeleteECSInstance(id, true); err != nil {
			return ctrl.Result{}, fmt.Errorf("delete ECS %s: %w", id, err)
		}
	default:
		return ctrl.Result{}, fmt.Errorf("unexpected ECS state %q", state)
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func confirmedAbsent(m *infra.AlibabaCloudMachine, now time.Time) bool {
	since, err := time.Parse(time.RFC3339Nano, m.Annotations[emptySince])
	if err != nil || since.After(now) || since.Before(m.DeletionTimestamp.Time) {
		m.Annotations[emptySince] = now.UTC().Format(time.RFC3339Nano)
		return false
	}
	return now.Sub(since) >= discoveryGrace
}

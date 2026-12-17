package client

import (
	"encoding/json"
	"fmt"

	"github.com/aliyun/alibaba-cloud-sdk-go/services/ecs"
)

// ECSIdentity is the expected identity from Kubernetes, never inferred from
// the result of the cloud query it is checking.
type ECSIdentity struct {
	MachineUID, ClusterUID, Namespace, Region, VPC, VSwitch string
}

func (i *InstanceDescription) HasIdentity() bool {
	for _, k := range []string{MachineUIDTagKey, ClusterUIDTagKey, MachineNamespaceTagKey} {
		if _, ok := i.Tags[k]; ok {
			return true
		}
	}
	return false
}

func (e ECSIdentity) Check(i *InstanceDescription, id string, legacy bool) error {
	if i == nil || id == "" || i.InstanceID != id || i.Status == "" || e.Region == "" || i.Region != e.Region {
		return fmt.Errorf("cannot verify ECS %q ID, region or state", id)
	}
	if (e.VPC != "" && i.VPC != e.VPC) || (e.VSwitch != "" && i.VSwitch != e.VSwitch) {
		return fmt.Errorf("ECS %s network mismatch", id)
	}
	if legacy && !i.HasIdentity() && e.VPC != "" && e.VSwitch != "" {
		return nil
	}
	if e.MachineUID == "" || e.ClusterUID == "" || e.Namespace == "" ||
		i.Tags[MachineUIDTagKey] != e.MachineUID || i.Tags[ClusterUIDTagKey] != e.ClusterUID || i.Tags[MachineNamespaceTagKey] != e.Namespace {
		return fmt.Errorf("ECS %s missing or conflicting machine UID, cluster UID or namespace", id)
	}
	return nil
}

// The SDK zeroes absent fields. An empty error envelope must never serve
// as proof of absence for creation or finalizer removal.
func validatePage(resp *ecs.DescribeInstancesResponse, page int) error {
	var body struct {
		PageNumber int
		PageSize   json.RawMessage
		NextToken  json.RawMessage
		TotalCount *int
		Instances  struct{ Instance []json.RawMessage }
	}
	if resp == nil || resp.BaseResponse == nil || json.Unmarshal(resp.GetHttpContentBytes(), &body) != nil ||
		body.TotalCount == nil || *body.TotalCount < 0 || body.Instances.Instance == nil ||
		len(body.Instances.Instance) != len(resp.Instances.Instance) || *body.TotalCount != resp.TotalCount {
		return fmt.Errorf("incomplete DescribeInstances response")
	}
	// Both lookups use numbered pages. Never mix token and offset pagination.
	var token string
	var size int
	if body.PageNumber != page || page < 1 ||
		(body.NextToken != nil && (string(body.NextToken) == "null" || json.Unmarshal(body.NextToken, &token) != nil || token != "")) ||
		(body.PageSize != nil && (json.Unmarshal(body.PageSize, &size) != nil || size != instancePageSize)) {
		return fmt.Errorf("unexpected DescribeInstances pagination on page %d", page)
	}
	remaining := resp.TotalCount - (page-1)*instancePageSize
	if remaining < 0 || len(resp.Instances.Instance) != min(instancePageSize, remaining) {
		return fmt.Errorf("incomplete DescribeInstances page %d", page)
	}
	return nil
}

const instancePageSize = 100

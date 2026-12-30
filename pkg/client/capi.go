package client

import (
	"fmt"
	"os"
	"strconv"

	"github.com/aliyun/alibaba-cloud-sdk-go/sdk"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth/credentials"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/requests"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/ecs"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/resourcemanager"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/slb"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/vpc"
	"k8s.io/klog/v2"
	runtimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/SammZhu/openshift-capi-alicloud/pkg/metrics"
)

// Tag is an Alibaba Cloud resource tag key-value pair.
type Tag struct {
	Key   string
	Value string
}

// DataDiskParam describes an additional data disk to attach at instance creation.
type DataDiskParam struct {
	Category         string
	Size             int
	PerformanceLevel string
	Encrypted        *bool
	KMSKeyID         string
}

// CreateInstanceParams holds the parameters for creating an ECS instance via CAPI.
type CreateInstanceParams struct {
	VPCID        string
	RegionID     string
	ZoneID       string
	InstanceType string
	ImageID      string
	// InstanceName sets the ECS instance display name (the "name" column in the
	// console). Empty leaves the Alibaba default, which is an opaque iZ<id>Z string
	// that is impossible to attribute to a Machine. The controller sets it to the
	// CAPI Machine name so a worker ECS reads e.g. "caworkers-c-xxxxx-yyyyy".
	InstanceName string
	// HostName sets the instance's OS hostname, which is what kubelet registers
	// itself under — so this, not InstanceName, is what the Kubernetes Node is
	// called. Empty leaves the Alibaba default (the same opaque iZ<id>Z), which
	// is why an un-named worker Node reads nothing like its Machine. The
	// controller sets it to the CAPI Machine name. Nodes are matched back to
	// their Machine through the InternalDNS address published from the instance
	// hostname, so the Node name and that address stay in step by construction.
	// A name Alibaba would reject is dropped rather than failing the create; see
	// hostNameOK.
	HostName                   string
	SecurityGroupIDs           []string
	VSwitchID                  string
	SystemDiskCategory         string
	SystemDiskSize             int
	SystemDiskPerformanceLevel string
	SystemDiskEncrypted        *bool
	SystemDiskKMSKeyID         string
	DataDisks                  []DataDiskParam
	RAMRoleName                string
	UserData                   string
	Tags                       []Tag
	ResourceGroupID            string
	// SpotStrategy is one of NoSpot / SpotWithPriceLimit / SpotAsPriceGo. Empty
	// means a regular pay-as-you-go instance.
	SpotStrategy string
	// SpotPriceLimit is the hourly price ceiling; only used with
	// SpotWithPriceLimit.
	SpotPriceLimit *float64
	// Instance metadata service (IMDS) hardening. The controller defaults these
	// to the secure baseline (HttpEndpoint=enabled, HttpTokens=required) so that
	// metadata access requires a token (IMDSv2-equivalent), mitigating SSRF.
	// Empty means "leave the Alibaba Cloud API default".
	HttpEndpoint string
	HttpTokens   string
	// HttpPutResponseHopLimit caps the metadata token TTL hop count; 0 leaves the
	// API default.
	HttpPutResponseHopLimit int
	// ClientToken makes RunInstances idempotent: the same token returns the
	// instance the first call created instead of creating another.  Without it,
	// two reconciles of one Machine that overlap each create an instance, and the
	// second one's providerID write is then rejected as immutable — leaving
	// spec.providerID and status.instanceID naming different instances, a Machine
	// that reports Ready and can never bind its Node.  Observed 2026-09-05, 15ms
	// between the two "Creating ECS instance" log lines.
	//
	// Must be ASCII and at most 64 characters; the controller passes the
	// AlibabaCloudMachine UID, which is stable across retries of the same object.
	ClientToken string
}

// CreateInstanceResponse is the normalised response from CreateECSInstance.
type CreateInstanceResponse struct {
	InstanceID string
}

// InstanceDescription is the normalised view of an ECS instance returned by DescribeInstanceByID.
type InstanceDescription struct {
	Region, VPC, VSwitch string
	Tags                 map[string]string
	InstanceID           string
	Status               string
	// HostName is the instance's OS hostname, which is also the name its kubelet
	// registers the Node under.  The machine approver looks up a Machine by
	// matching the node name against a MachineAddress of type InternalDNS, so the
	// controller has to carry this through — without it that lookup cannot
	// succeed and the approver falls back to slower, weaker checks.
	HostName        string
	InnerIpAddress  struct{ IpAddress []string }
	PublicIpAddress struct{ IpAddress []string }
}

// ClientBuilderFunc creates an Alibaba Cloud Client for the given region using
// credentials resolved from the in-cluster controller-runtime client.
type ClientBuilderFunc func(c runtimeclient.Client, region string) (Client, error)

const (
	// defaultRoleSessionName labels the STS session when assuming a RAM role.
	defaultRoleSessionName = "capa-controller"
	// defaultRoleSessionExpiration is the STS token lifetime (seconds); the SDK
	// refreshes before expiry. 3600s is the RAM-role default max session.
	defaultRoleSessionExpiration = 3600
)

// resolveCredential builds an Alibaba Cloud SDK credential for CAPA, preferring
// rotation-friendly identities (auto-refreshed STS credentials, no long-lived
// secret) over static AccessKeys — the least-privilege default (P3-CAPA.30).
// See docs/RAM-POLICY.md for the minimal RAM policy.
//
// Precedence (highest first):
//  1. Explicitly named ECS RAM role — env ALIBABA_CLOUD_ECS_METADATA.
//  2. RAM RoleArn (AssumeRole) — env ALIBABA_CLOUD_ROLE_ARN with base
//     ALIBABA_CLOUD_ACCESS_KEY_{ID,SECRET}. The base key needs only
//     sts:AssumeRole; the SDK assumes the scoped role and auto-refreshes its
//     short-lived STS token. Optional ALIBABA_CLOUD_ROLE_SESSION_NAME /
//     ALIBABA_CLOUD_ROLE_SESSION_EXPIRATION.
//  3. Static AccessKey — env ALIBABA_CLOUD_ACCESS_KEY_{ID,SECRET} (or the older
//     ALIBABACLOUD_* spelling). Explicit opt-in for dev / non-ECS. NOT rotated:
//     changing it requires restarting the controller.
//  4. Default — auto-discover the instance RAM role from the metadata service.
//     The recommended production path: the SDK fetches and refreshes STS
//     credentials automatically. Fails at first API call if the controller ECS
//     has no RAM role attached.
func resolveCredential() auth.Credential {
	cred, _ := resolveCredentialFrom(os.Getenv)
	return cred
}

// CredentialSource returns a secret-free description of the credential mode the
// controller will use, for startup observability (G6).
func CredentialSource() string {
	if oidcSelected() {
		return "OIDC AssumeRoleWithOIDC"
	}
	_, src := resolveCredentialFrom(os.Getenv)
	return src
}

// resolveCredentialFrom is the testable core (env lookup injected). It returns
// both the SDK credential and a secret-free label of the chosen source.
func resolveCredentialFrom(getenv func(string) string) (auth.Credential, string) {
	if role := getenv("ALIBABA_CLOUD_ECS_METADATA"); role != "" {
		src := fmt.Sprintf("ECS RAM role (explicit: %s)", role)
		klog.V(2).Infof("alibaba: credential source = %s", src)
		return credentials.NewEcsRamRoleCredential(role), src
	}

	ak := firstNonEmptyFrom(getenv, "ALIBABA_CLOUD_ACCESS_KEY_ID", "ALIBABACLOUD_ACCESS_KEY_ID")
	sk := firstNonEmptyFrom(getenv, "ALIBABA_CLOUD_ACCESS_KEY_SECRET", "ALIBABACLOUD_ACCESS_KEY_SECRET")

	// RAM RoleArn (AssumeRole): a base AccessKey that only needs sts:AssumeRole
	// assumes a scoped role; the SDK fetches + auto-refreshes short-lived STS
	// tokens for it. Stronger than a static AccessKey — the base key carries no
	// service permissions and the working credential is rotated.
	if roleArn := getenv("ALIBABA_CLOUD_ROLE_ARN"); roleArn != "" {
		if ak != "" && sk != "" {
			session := firstNonEmptyFrom(getenv, "ALIBABA_CLOUD_ROLE_SESSION_NAME")
			if session == "" {
				session = defaultRoleSessionName
			}
			src := fmt.Sprintf("RAM RoleArn AssumeRole (role=%s, session=%s)", roleArn, session)
			klog.V(2).Infof("alibaba: credential source = %s", src)
			return credentials.NewRamRoleArnCredential(ak, sk, roleArn, session, roleSessionExpirationFrom(getenv)), src
		}
		klog.Warning("alibaba: ALIBABA_CLOUD_ROLE_ARN is set but base ALIBABA_CLOUD_ACCESS_KEY_{ID,SECRET} " +
			"is missing; cannot AssumeRole — ignoring and falling through")
	}

	if ak != "" && sk != "" {
		const src = "static AccessKey from environment (no auto-rotation; prefer an ECS RAM role or ALIBABA_CLOUD_ROLE_ARN in production)"
		klog.V(2).Infof("alibaba: credential source = %s", src)
		return credentials.NewAccessKeyCredential(ak, sk), src
	}
	if (ak == "") != (sk == "") {
		klog.Warning("alibaba: only one of ACCESS_KEY_ID/SECRET set; ignoring partial AccessKey")
	}

	const src = "ECS RAM role (auto-discovered from metadata)"
	klog.V(2).Infof("alibaba: credential source = %s", src)
	return credentials.NewEcsRamRoleCredential(""), src
}

func firstNonEmpty(keys ...string) string {
	return firstNonEmptyFrom(os.Getenv, keys...)
}

func firstNonEmptyFrom(getenv func(string) string, keys ...string) string {
	for _, k := range keys {
		if v := getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// roleSessionExpirationFrom reads ALIBABA_CLOUD_ROLE_SESSION_EXPIRATION (seconds),
// falling back to defaultRoleSessionExpiration when unset, unparseable, or below
// the STS minimum (900s). No upper clamp — STS validates against the role's max
// session duration.
func roleSessionExpirationFrom(getenv func(string) string) int {
	if v := getenv("ALIBABA_CLOUD_ROLE_SESSION_EXPIRATION"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 900 {
			return n
		}
	}
	return defaultRoleSessionExpiration
}

// NewCAPIClient creates an Alibaba Cloud Client suitable for CAPI controllers.
// controllerCredential selects OIDC or the unchanged legacy resolver.
func NewCAPIClient(_ runtimeclient.Client, regionID string) (Client, error) {
	cred, err := controllerCredential()
	if err != nil {
		return nil, err
	}
	sdkConfig := &sdk.Config{
		UserAgent: machineProviderUserAgent,
		Scheme:    "HTTPS",
		// SDK-level retry covers transport errors and HTTP 5xx. Throttling (4xx
		// Throttling* codes) is handled separately by retryThrottled with backoff,
		// since the SDK's built-in retry neither matches those codes nor sleeps.
		AutoRetry:    true,
		MaxRetryTime: 3,
	}

	// Apsara Stack needs different endpoints, plain HTTP and per-request
	// organisation/resource-group headers; see applyApsaraOverrides.  A no-op
	// unless the environment asks for it.
	if applyApsaraOverrides(sdkConfig, regionID) {
		klog.V(2).Infof("alibaba: Apsara overrides active for region %s", regionID)
	}

	ecsClient, err := ecs.NewClientWithOptions(regionID, sdkConfig, cred)
	if err != nil {
		return nil, fmt.Errorf("failed to create ECS client for region %s: %w", regionID, err)
	}

	vpcClient, err := newVPCClient(regionID, sdkConfig, cred)
	if err != nil {
		return nil, err
	}

	slbClient, err := newSLBClient(regionID, sdkConfig, cred)
	if err != nil {
		return nil, err
	}

	rmClient, err := newRMClient(regionID, sdkConfig, cred)
	if err != nil {
		return nil, err
	}

	rotating, _ := cred.(*oidcProvider)
	return &alibabacloudClient{
		oidc:      rotating,
		ecsClient: ecsClient,
		vpcClient: vpcClient,
		slbClient: slbClient,
		rmClient:  rmClient,
	}, nil
}

func newVPCClient(regionID string, sdkConfig *sdk.Config, cred auth.Credential) (*vpc.Client, error) {
	c, err := vpc.NewClientWithOptions(regionID, sdkConfig, cred)
	if err != nil {
		return nil, fmt.Errorf("failed to create VPC client: %w", err)
	}
	return c, nil
}

func newSLBClient(regionID string, sdkConfig *sdk.Config, cred auth.Credential) (*slb.Client, error) {
	c, err := slb.NewClientWithOptions(regionID, sdkConfig, cred)
	if err != nil {
		return nil, fmt.Errorf("failed to create SLB client: %w", err)
	}
	return c, nil
}

func newRMClient(regionID string, sdkConfig *sdk.Config, cred auth.Credential) (*resourcemanager.Client, error) {
	c, err := resourcemanager.NewClientWithOptions(regionID, sdkConfig, cred)
	if err != nil {
		return nil, fmt.Errorf("failed to create ResourceManager client: %w", err)
	}
	return c, nil
}

// DescribeInstanceByID fetches a single ECS instance by its ID.
// Returns nil if the instance does not exist.
func (c *alibabacloudClient) DescribeInstanceByID(instanceID string) (*InstanceDescription, error) {
	req := ecs.CreateDescribeInstancesRequest()
	req.InstanceIds = fmt.Sprintf(`["%s"]`, instanceID)
	req.PageNumber = requests.NewInteger(1)
	req.PageSize = requests.NewInteger(instancePageSize)

	var resp *ecs.DescribeInstancesResponse
	err := retryThrottled("DescribeInstances", func() (e error) {
		resp, e = c.ecsClient.DescribeInstances(req)
		return e
	})
	if err != nil {
		return nil, fmt.Errorf("DescribeInstances(%s): %w", instanceID, err)
	}
	if err := validatePage(resp, 1); err != nil {
		return nil, err
	}
	if resp.TotalCount != len(resp.Instances.Instance) || resp.TotalCount > 1 {
		return nil, fmt.Errorf("ambiguous DescribeInstances response for %s", instanceID)
	}
	if len(resp.Instances.Instance) == 0 {
		return nil, nil
	}
	inst := resp.Instances.Instance[0]
	if inst.InstanceId != instanceID || inst.Status == "" {
		return nil, fmt.Errorf("unexpected DescribeInstances result for %s", instanceID)
	}
	tags := map[string]string{}
	for _, tag := range inst.Tags.Tag {
		if _, dup := tags[tag.TagKey]; dup || tag.TagKey == "" {
			return nil, fmt.Errorf("invalid or duplicate tag on ECS %s", instanceID)
		}
		tags[tag.TagKey] = tag.TagValue
	}
	desc := &InstanceDescription{
		Region: inst.RegionId, VPC: inst.VpcAttributes.VpcId, VSwitch: inst.VpcAttributes.VSwitchId, Tags: tags,
		InstanceID: inst.InstanceId,
		Status:     inst.Status,
		HostName:   inst.HostName,
	}
	desc.InnerIpAddress.IpAddress = inst.InnerIpAddress.IpAddress
	desc.PublicIpAddress.IpAddress = inst.PublicIpAddress.IpAddress
	return desc, nil
}

// DeleteECSInstance stops (if force=true) and deletes an ECS instance by ID.
// It is idempotent: returns nil if the instance no longer exists.
func (c *alibabacloudClient) DeleteECSInstance(instanceID string, force bool) error {
	// First stop the instance so it can be deleted.
	stopReq := ecs.CreateStopInstanceRequest()
	stopReq.InstanceId = instanceID
	if force {
		stopReq.ForceStop = "true"
	}
	if _, err := c.ecsClient.StopInstance(stopReq); err != nil {
		// If the instance is already stopped or not found, proceed to delete.
		klog.Warningf("StopInstance(%s) returned: %v (proceeding to delete)", instanceID, err)
	}

	delReq := ecs.CreateDeleteInstanceRequest()
	delReq.InstanceId = instanceID
	delReq.Force = "true" // allows deletion from Stopping/Stopped states
	if err := retryThrottled("DeleteInstance", func() error {
		_, e := c.ecsClient.DeleteInstance(delReq)
		return e
	}); err != nil {
		metrics.ObserveInstanceOp("delete", err)
		return fmt.Errorf("DeleteInstance(%s): %w", instanceID, err)
	}
	metrics.ObserveInstanceOp("delete", nil)
	klog.Infof("Deleted ECS instance %s", instanceID)
	return nil
}

// ModifyInstanceMetadata updates the instance's metadata-service (IMDS) options.
// Empty httpEndpoint/httpTokens and a non-positive hopLimit are left unchanged.
func (c *alibabacloudClient) ModifyInstanceMetadata(instanceID, httpEndpoint, httpTokens string, hopLimit int) error {
	req := ecs.CreateModifyInstanceMetadataOptionsRequest()
	req.InstanceId = instanceID
	if httpEndpoint != "" {
		req.HttpEndpoint = httpEndpoint
	}
	if httpTokens != "" {
		req.HttpTokens = httpTokens
	}
	if hopLimit > 0 {
		req.HttpPutResponseHopLimit = requests.NewInteger(hopLimit)
	}
	if err := retryThrottled("ModifyInstanceMetadataOptions", func() error {
		_, e := c.ecsClient.ModifyInstanceMetadataOptions(req)
		return e
	}); err != nil {
		metrics.ObserveInstanceOp("harden", err)
		return fmt.Errorf("ModifyInstanceMetadataOptions(%s): %w", instanceID, err)
	}
	metrics.ObserveInstanceOp("harden", nil)
	klog.Infof("Hardened IMDS options on %s (httpTokens=%s)", instanceID, httpTokens)
	return nil
}

// InstanceTypeCapacity returns the vCPU count and memory (MiB) of an ECS instance
// type via DescribeInstanceTypes. Used to populate AlibabaCloudMachineTemplate
// status.capacity for cluster-autoscaler scale-from-zero. The region is taken from
// the client (the SDK signer fills RegionId); specs are region-independent.
func (c *alibabacloudClient) InstanceTypeCapacity(instanceType string) (int64, int64, error) {
	req := ecs.CreateDescribeInstanceTypesRequest()
	req.InstanceTypes = &[]string{instanceType}
	var resp *ecs.DescribeInstanceTypesResponse
	err := retryThrottled("DescribeInstanceTypes", func() (e error) {
		resp, e = c.ecsClient.DescribeInstanceTypes(req)
		return e
	})
	if err != nil {
		return 0, 0, fmt.Errorf("DescribeInstanceTypes(%s): %w", instanceType, err)
	}
	for _, it := range resp.InstanceTypes.InstanceType {
		if it.InstanceTypeId == instanceType {
			// MemorySize is GiB (float, e.g. 16.0); convert to MiB.
			return int64(it.CpuCoreCount), int64(it.MemorySize * 1024), nil
		}
	}
	return 0, 0, fmt.Errorf("instance type %q not found by DescribeInstanceTypes", instanceType)
}

// Identity tags are reserved for the controller. Names are descriptive only;
// the Kubernetes object UID is the durable ownership and retry key.
const (
	MachineNameTagKey      = "k8s.io/cluster-api-machine"
	MachineUIDTagKey       = "k8s.io/cluster-api-machine-uid"
	ClusterUIDTagKey       = "k8s.io/cluster-api-cluster-uid"
	MachineNamespaceTagKey = "k8s.io/cluster-api-namespace"
)

func tagValue(tags []Tag, key string) string {
	for _, t := range tags {
		if t.Key == key {
			return t.Value
		}
	}
	return ""
}

func machineTag(tags []Tag) string { return tagValue(tags, MachineNameTagKey) }

// FindInstanceByTag fails closed on ambiguous results, including across pages.
// Callers must use MachineUIDTagKey for ownership-sensitive operations.
func (c *alibabacloudClient) FindInstanceByTag(region, key, value string) (string, error) {
	if region == "" || key == "" || value == "" {
		return "", fmt.Errorf("instance lookup requires region and non-empty identity tag")
	}
	req := ecs.CreateDescribeInstancesRequest()
	req.RegionId = region
	req.Tag = &[]ecs.DescribeInstancesTag{{Key: key, Value: value}}
	req.PageSize = requests.NewInteger(instancePageSize)
	found := ""
	total, seen := -1, 0
	for page := 1; ; page++ {
		req.PageNumber = requests.NewInteger(page)
		var resp *ecs.DescribeInstancesResponse
		err := retryThrottled("DescribeInstances", func() (e error) { resp, e = c.ecsClient.DescribeInstances(req); return e })
		if err != nil {
			return "", fmt.Errorf("DescribeInstances by identity tag: %w", err)
		}
		if err := validatePage(resp, page); err != nil {
			return "", err
		}
		if total < 0 {
			total = resp.TotalCount
		}
		if resp.TotalCount != total {
			return "", fmt.Errorf("inconsistent ECS pagination")
		}
		seen += len(resp.Instances.Instance)
		for _, inst := range resp.Instances.Instance {
			if inst.InstanceId == "" || inst.Status == "" {
				return "", fmt.Errorf("incomplete ECS match")
			}
			if inst.Status == "Deleted" {
				continue
			}
			if found != "" {
				return "", fmt.Errorf("multiple ECS instances match %s=%s; refusing automatic adoption or deletion", key, value)
			}
			found = inst.InstanceId
		}
		if seen >= total {
			if seen != total {
				return "", fmt.Errorf("incomplete ECS identity result")
			}
			break
		}
	}
	return found, nil
}

// CreateECSInstance creates an ECS instance and returns its ID.
// hostNameOK reports whether name is usable as a Linux ECS hostname: 2-64
// characters of letters, digits, hyphens and dots, starting and ending
// alphanumeric, with no doubled separator and at least one non-digit.
// RunInstances rejects anything else, so the caller drops a failing name rather
// than losing the instance to a validation error. CAPI Machine names satisfy
// this in every ordinary case — the guard is for the long or oddly shaped ones.
func hostNameOK(name string) bool {
	if len(name) < 2 || len(name) > 64 {
		return false
	}
	allDigits := true
	for i := 0; i < len(name); i++ {
		ch := name[i]
		switch {
		case ch >= '0' && ch <= '9':
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z':
			allDigits = false
		case ch == '-' || ch == '.':
			allDigits = false
			// Separators may not lead, trail, or double up.
			if i == 0 || i == len(name)-1 {
				return false
			}
			if prev := name[i-1]; prev == '-' || prev == '.' {
				return false
			}
		default:
			return false
		}
	}
	return !allDigits
}

func (c *alibabacloudClient) CreateECSInstance(params CreateInstanceParams) (*CreateInstanceResponse, error) {
	uid := tagValue(params.Tags, MachineUIDTagKey)
	if uid == "" || params.ClientToken != uid {
		return nil, fmt.Errorf("instance creation requires matching machine UID tag and ClientToken")
	}
	existing, err := c.FindInstanceByTag(params.RegionID, MachineUIDTagKey, uid)
	if err != nil {
		return nil, err
	}
	if existing != "" {
		i, err := c.DescribeInstanceByID(existing)
		if err != nil {
			return nil, err
		}
		expected := ECSIdentity{MachineUID: uid, ClusterUID: tagValue(params.Tags, ClusterUIDTagKey), Namespace: tagValue(params.Tags, MachineNamespaceTagKey), Region: params.RegionID, VPC: params.VPCID, VSwitch: params.VSwitchID}
		if err := expected.Check(i, existing, false); err != nil {
			return nil, err
		}
		klog.Infof("adopting existing ECS instance %s for machine UID %s", existing, uid)
		metrics.ObserveInstanceOp("adopt", nil)
		return &CreateInstanceResponse{InstanceID: existing}, nil
	}

	req := ecs.CreateRunInstancesRequest()
	req.RegionId = params.RegionID
	req.ZoneId = params.ZoneID
	req.InstanceType = params.InstanceType
	req.ImageId = params.ImageID
	if params.InstanceName != "" {
		req.InstanceName = params.InstanceName
	}
	if params.HostName != "" {
		if hostNameOK(params.HostName) {
			req.HostName = params.HostName
		} else {
			// Dropping the hostname costs readability; a rejected RunInstances
			// would cost the whole scale-up, so degrade instead of failing.
			klog.Warningf("not usable as an ECS hostname, leaving the Alibaba default: %q", params.HostName)
		}
	}
	req.VSwitchId = params.VSwitchID
	req.SystemDiskCategory = params.SystemDiskCategory
	req.SystemDiskSize = fmt.Sprintf("%d", params.SystemDiskSize)
	req.SystemDiskPerformanceLevel = params.SystemDiskPerformanceLevel
	req.RamRoleName = params.RAMRoleName
	req.UserData = params.UserData
	req.ResourceGroupId = params.ResourceGroupID
	req.Amount = "1"
	// Idempotency.  See CreateInstanceParams.ClientToken.
	if params.ClientToken != "" {
		req.ClientToken = params.ClientToken
	}

	// System-disk encryption + KMS key are not typed fields on RunInstancesRequest
	// in this SDK version (only SystemDisk.PerformanceLevel is). Inject them as raw
	// query params — InitParams merges struct-tag fields into this same map at call
	// time without clobbering manually-set entries.
	if params.SystemDiskEncrypted != nil && *params.SystemDiskEncrypted {
		req.GetQueryParams()["SystemDisk.Encrypted"] = "true"
		if params.SystemDiskKMSKeyID != "" {
			req.GetQueryParams()["SystemDisk.KMSKeyId"] = params.SystemDiskKMSKeyID
		}
	}

	if params.SpotStrategy != "" {
		req.SpotStrategy = params.SpotStrategy
	}
	if params.SpotPriceLimit != nil {
		req.SpotPriceLimit = requests.NewFloat(*params.SpotPriceLimit)
	}

	// Instance metadata service hardening (IMDSv2). With HttpTokens=required the
	// node's metadata can only be read with a session token, mitigating SSRF.
	if params.HttpEndpoint != "" {
		req.HttpEndpoint = params.HttpEndpoint
	}
	if params.HttpTokens != "" {
		req.HttpTokens = params.HttpTokens
	}
	if params.HttpPutResponseHopLimit > 0 {
		req.HttpPutResponseHopLimit = requests.NewInteger(params.HttpPutResponseHopLimit)
	}

	if len(params.SecurityGroupIDs) > 0 {
		ids := make([]string, len(params.SecurityGroupIDs))
		copy(ids, params.SecurityGroupIDs)
		req.SecurityGroupIds = &ids
	}

	// Bind the system disk's lifecycle to the instance explicitly. Pay-as-you-go
	// system disks are already released with the instance, but setting it removes
	// any ambiguity and guards against a misconfigured retained system disk
	// becoming an orphan that keeps billing after the Machine is gone.
	req.GetQueryParams()["SystemDisk.DeleteWithInstance"] = "true"

	if len(params.DataDisks) > 0 {
		disks := make([]ecs.RunInstancesDataDisk, len(params.DataDisks))
		for i, d := range params.DataDisks {
			disks[i] = ecs.RunInstancesDataDisk{
				Category:         d.Category,
				Size:             fmt.Sprintf("%d", d.Size),
				PerformanceLevel: d.PerformanceLevel,
				KMSKeyId:         d.KMSKeyID,
				// Disks created with the instance must die with it — otherwise a
				// deleted Machine leaves orphan data disks billing indefinitely.
				DeleteWithInstance: "true",
			}
			if d.Encrypted != nil {
				disks[i].Encrypted = strconv.FormatBool(*d.Encrypted)
			}
		}
		req.DataDisk = &disks
	}

	tags := make([]ecs.RunInstancesTag, len(params.Tags))
	for i, t := range params.Tags {
		tags[i] = ecs.RunInstancesTag{Key: t.Key, Value: t.Value}
	}
	req.Tag = &tags

	var resp *ecs.RunInstancesResponse
	err = retryThrottled("RunInstances", func() (e error) {
		resp, e = c.ecsClient.RunInstances(req)
		if c.oidc != nil && e != nil {
			e = safeCreateError(e)
		}
		return e
	})
	if err != nil {
		metrics.ObserveInstanceOp("create", err)
		return nil, fmt.Errorf("RunInstances: %w", err)
	}
	if len(resp.InstanceIdSets.InstanceIdSet) == 0 {
		metrics.ObserveInstanceOp("create", fmt.Errorf("no instance IDs"))
		return nil, fmt.Errorf("RunInstances returned no instance IDs")
	}
	instanceID := resp.InstanceIdSets.InstanceIdSet[0]
	metrics.ObserveInstanceOp("create", nil)
	klog.Infof("Created ECS instance %s", instanceID)

	// Propagate the instance tags to every resource created with the instance —
	// disks (system + data) and network interfaces (ENIs) — for cost allocation.
	// RunInstances tags only the instance itself, so finance cannot attribute
	// storage/network spend by tag unless we stamp the child resources too. This
	// is best-effort: the instance already exists, so a tagging failure must not
	// fail provisioning — log and continue.
	if len(params.Tags) > 0 {
		c.tagInstanceDisks(params.RegionID, instanceID, params.Tags)
		c.tagInstanceENIs(params.RegionID, instanceID, params.Tags)
	}
	return &CreateInstanceResponse{InstanceID: instanceID}, nil
}

// toTagResourcesTags converts CAPA tags to the ECS TagResources shape.
func toTagResourcesTags(tags []Tag) []ecs.TagResourcesTag {
	out := make([]ecs.TagResourcesTag, len(tags))
	for i, t := range tags {
		out[i] = ecs.TagResourcesTag{Key: t.Key, Value: t.Value}
	}
	return out
}

// tagInstanceDisks applies tags to all disks attached to the given instance.
// Best-effort: every failure is logged and swallowed.
func (c *alibabacloudClient) tagInstanceDisks(region, instanceID string, tags []Tag) {
	dreq := ecs.CreateDescribeDisksRequest()
	dreq.RegionId = region
	dreq.InstanceId = instanceID
	dresp, err := c.ecsClient.DescribeDisks(dreq)
	if err != nil {
		klog.Warningf("tag disks: DescribeDisks(%s): %v", instanceID, err)
		return
	}
	ids := make([]string, 0, len(dresp.Disks.Disk))
	for _, d := range dresp.Disks.Disk {
		if d.DiskId != "" {
			ids = append(ids, d.DiskId)
		}
	}
	if len(ids) == 0 {
		return
	}

	treq := ecs.CreateTagResourcesRequest()
	treq.RegionId = region
	treq.ResourceType = "disk"
	treq.ResourceId = &ids
	ttags := toTagResourcesTags(tags)
	treq.Tag = &ttags
	if err := retryThrottled("TagResources(disk)", func() error {
		_, e := c.ecsClient.TagResources(treq)
		return e
	}); err != nil {
		klog.Warningf("tag disks: TagResources(%v): %v", ids, err)
		return
	}
	klog.V(2).Infof("tagged %d disk(s) of instance %s for cost allocation", len(ids), instanceID)
}

// tagInstanceENIs applies tags to all network interfaces (ENIs) attached to the
// given instance, so network spend is attributable by tag. Best-effort: every
// failure is logged and swallowed.
func (c *alibabacloudClient) tagInstanceENIs(region, instanceID string, tags []Tag) {
	nreq := ecs.CreateDescribeNetworkInterfacesRequest()
	nreq.RegionId = region
	nreq.InstanceId = instanceID
	nresp, err := c.ecsClient.DescribeNetworkInterfaces(nreq)
	if err != nil {
		klog.Warningf("tag enis: DescribeNetworkInterfaces(%s): %v", instanceID, err)
		return
	}
	ids := make([]string, 0, len(nresp.NetworkInterfaceSets.NetworkInterfaceSet))
	for _, ni := range nresp.NetworkInterfaceSets.NetworkInterfaceSet {
		if ni.NetworkInterfaceId != "" {
			ids = append(ids, ni.NetworkInterfaceId)
		}
	}
	if len(ids) == 0 {
		return
	}

	treq := ecs.CreateTagResourcesRequest()
	treq.RegionId = region
	treq.ResourceType = "eni"
	treq.ResourceId = &ids
	ttags := toTagResourcesTags(tags)
	treq.Tag = &ttags
	if err := retryThrottled("TagResources(eni)", func() error {
		_, e := c.ecsClient.TagResources(treq)
		return e
	}); err != nil {
		klog.Warningf("tag enis: TagResources(%v): %v", ids, err)
		return
	}
	klog.V(2).Infof("tagged %d ENI(s) of instance %s for cost allocation", len(ids), instanceID)
}

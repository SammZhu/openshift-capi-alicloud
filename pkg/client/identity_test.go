package client

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aliyun/alibaba-cloud-sdk-go/sdk"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth/credentials"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/ecs"
)

type identityTransport func(*http.Request) (*http.Response, error)

func (f identityTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func identityClient(t *testing.T, response func(*http.Request) string) *alibabacloudClient {
	t.Helper()
	transport := identityTransport(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(response(r)))}, nil
	})
	cfg := sdk.NewConfig()
	cfg.Transport = transport
	c, err := ecs.NewClientWithOptions("cn-test", cfg, credentials.NewAccessKeyCredential("test-id", "test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	return &alibabacloudClient{ecsClient: c}
}

func TestCreateAdoptionUsesUIDAcrossSameNamesAndRecreation(t *testing.T) {
	c := identityClient(t, func(r *http.Request) string {
		if ids := r.Form.Get("InstanceIds"); ids != "" {
			id := strings.Trim(ids, "[\"]")
			return fmt.Sprintf(`{"PageNumber":1,"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"%s","Status":"Running","RegionId":"cn-test","Tags":{"Tag":[{"TagKey":"%s","TagValue":"%s"},{"TagKey":"%s","TagValue":"cluster"},{"TagKey":"%s","TagValue":"ns"}]}}]}}`, id, MachineUIDTagKey, strings.TrimPrefix(id, "i-"), ClusterUIDTagKey, MachineNamespaceTagKey)
		}
		if r.Form.Get("Tag.1.Key") != MachineUIDTagKey {
			t.Fatalf("lookup is not UID scoped: %v", r.Form)
		}
		uid := r.Form.Get("Tag.1.Value")
		return fmt.Sprintf(`{"PageNumber":1,"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-%s","Status":"Running"}]}}`, uid)
	})
	for _, uid := range []string{"namespace-a", "namespace-b", "recreated-object"} {
		got, err := c.CreateECSInstance(CreateInstanceParams{RegionID: "cn-test", ClientToken: uid, Tags: []Tag{{Key: MachineNameTagKey, Value: "same-name"}, {Key: MachineUIDTagKey, Value: uid}, {Key: ClusterUIDTagKey, Value: "cluster"}, {Key: MachineNamespaceTagKey, Value: "ns"}}})
		if err != nil || got.InstanceID != "i-"+uid {
			t.Fatalf("uid %s: got=%v err=%v", uid, got, err)
		}
	}
}

func TestLookupRejectsAmbiguousIdentityAcrossPages(t *testing.T) {
	pages := 0
	c := identityClient(t, func(r *http.Request) string {
		pages++
		rows := []string{fmt.Sprintf(`{"InstanceId":"i-%d","Status":"Running"}`, pages)}
		if pages == 1 {
			for n := 1; n < 100; n++ {
				rows = append(rows, fmt.Sprintf(`{"InstanceId":"i-d%d","Status":"Deleted"}`, n))
			}
		}
		return fmt.Sprintf(`{"PageNumber":%s,"PageSize":100,"TotalCount":101,"Instances":{"Instance":[%s]}}`, r.Form.Get("PageNumber"), strings.Join(rows, ","))
	})
	if id, err := c.FindInstanceByTag("cn-test", MachineUIDTagKey, "uid"); err == nil || id != "" || pages != 2 {
		t.Fatalf("id=%q err=%v pages=%d", id, err, pages)
	}
}

func TestCreateRejectsMissingOrMismatchedIdentity(t *testing.T) {
	c := &alibabacloudClient{}
	for _, p := range []CreateInstanceParams{{}, {ClientToken: "uid"}, {ClientToken: "other", Tags: []Tag{{Key: MachineUIDTagKey, Value: "uid"}}}} {
		if _, err := c.CreateECSInstance(p); err == nil {
			t.Fatal("unidentified create accepted")
		}
	}
	if _, err := c.FindInstanceByTag("cn-test", MachineUIDTagKey, ""); err == nil {
		t.Fatal("empty identity accepted")
	}
}

func TestBadOwnershipResponse(t *testing.T) {
	for _, body := range []string{`{}`, `{"PageNumber":1,"TotalCount":0}`, `{"PageNumber":1,"TotalCount":1,"Instances":{"Instance":[]}}`, `{"PageNumber":1,"TotalCount":0,"Instances":{"Instance":[{"Status":"Running","InstanceId":"i-a"}]}}`} {
		c := identityClient(t, func(*http.Request) string { return body })
		if _, err := c.DescribeInstanceByID("i-a"); err == nil {
			t.Fatal(body)
		}
		if _, err := c.FindInstanceByTag("cn-test", MachineUIDTagKey, "uid"); err == nil {
			t.Fatal(body)
		}
	}
}

func TestAdoptionRejectsForeignDetail(t *testing.T) {
	calls := 0
	c := identityClient(t, func(r *http.Request) string {
		calls++
		if r.Form.Get("Action") != "DescribeInstances" {
			t.Fatal("unexpected write")
		}
		return `{"PageNumber":1,"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-a","RegionId":"cn-test","Status":"Running","Tags":{"Tag":[{"TagKey":"k8s.io/cluster-api-machine-uid","TagValue":"other"}]}}]}}`
	})
	_, err := c.CreateECSInstance(CreateInstanceParams{RegionID: "cn-test", ClientToken: "uid", Tags: []Tag{{MachineUIDTagKey, "uid"}, {ClusterUIDTagKey, "cluster"}, {MachineNamespaceTagKey, "ns"}}})
	if err == nil || calls != 2 {
		t.Fatal(err, calls)
	}
}

func TestAbsenceRequiresCompleteNumberedPage(t *testing.T) {
	for _, extra := range []string{`"PageNumber":1,"NextToken":"more"`, `"PageNumber":2`, `"PageNumber":0`, `"PageNumber":1,"PageSize":0`, `"PageNumber":1,"NextToken":null`, `"PageNumber":1,"PageSize":10`, `"PageSize":100`, `"PageNumber":1,"PageSize":100,"NextToken":""`} {
		c := identityClient(t, func(r *http.Request) string {
			if r.Form.Get("PageNumber") != "1" || r.Form.Get("PageSize") != "100" || r.Form.Get("Action") != "DescribeInstances" {
				t.Fatal("unexpected request")
			}
			return `{"TotalCount":0,"Instances":{"Instance":[]},` + extra + `}`
		})
		valid := strings.HasSuffix(extra, `"NextToken":""`)
		if inst, err := c.DescribeInstanceByID("i-a"); inst != nil || (err == nil) != valid {
			t.Fatal(extra, err)
		}
		if id, err := c.FindInstanceByTag("cn-test", MachineUIDTagKey, "uid"); id != "" || (err == nil) != valid {
			t.Fatal(extra, err)
		}
	}
}

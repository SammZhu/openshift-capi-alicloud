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
		if r.Form.Get("Tag.1.Key") != MachineUIDTagKey {
			t.Fatalf("lookup is not UID scoped: %v", r.Form)
		}
		uid := r.Form.Get("Tag.1.Value")
		return fmt.Sprintf(`{"TotalCount":1,"Instances":{"Instance":[{"InstanceId":"i-%s","Status":"Running"}]}}`, uid)
	})
	for _, uid := range []string{"namespace-a", "namespace-b", "recreated-object"} {
		got, err := c.CreateECSInstance(CreateInstanceParams{RegionID: "cn-test", ClientToken: uid, Tags: []Tag{{Key: MachineNameTagKey, Value: "same-name"}, {Key: MachineUIDTagKey, Value: uid}}})
		if err != nil || got.InstanceID != "i-"+uid {
			t.Fatalf("uid %s: got=%v err=%v", uid, got, err)
		}
	}
}

func TestLookupRejectsAmbiguousIdentityAcrossPages(t *testing.T) {
	pages := 0
	c := identityClient(t, func(r *http.Request) string {
		pages++
		return fmt.Sprintf(`{"TotalCount":101,"Instances":{"Instance":[{"InstanceId":"i-%s","Status":"Running"}]}}`, r.Form.Get("PageNumber"))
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

package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth"
	"github.com/aliyun/alibaba-cloud-sdk-go/services/ecs"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func oidcEnv(t *testing.T) map[string]string {
	return map[string]string{
		tokenEnv:                 filepath.Join(t.TempDir(), "token"),
		providerEnv:              "acs:ram::1234567890123456:oidc-provider/test",
		"ALIBABA_CLOUD_ROLE_ARN": "acs:ram::1234567890123456:role/test",
		endpointEnv:              "sts.cn-wulanchabu.aliyuncs.com",
	}
}

func TestOIDCConfig(t *testing.T) {
	for k, v := range map[string]string{
		tokenEnv:                     "relative",
		providerEnv:                  "acs:ram::1234567890123457:oidc-provider/test",
		"ALIBABA_CLOUD_ROLE_ARN":     "",
		endpointEnv:                  "sts.cn-test.aliyuncs.com.example.com",
		"ALIBABA_CLOUD_ECS_METADATA": "role", "ALIBABACLOUD_ACCESS_KEY_ID": "dummy",
		"ALIBABA_CLOUD_ACCESS_KEY_SECRET":       "dummy",
		"ALIBABA_CLOUD_SCHEME":                  "http",
		"ALIBABA_CLOUD_ENDPOINT_ECS":            "example.com",
		"ALIBABA_CLOUD_ROLE_SESSION_EXPIRATION": "899",
		"ALIBABA_CLOUD_ROLE_SESSION_NAME":       "*",
	} {
		e := oidcEnv(t)
		e[k] = v
		if _, err := readOIDC(envFunc(e)); err == nil {
			t.Errorf("accepted invalid %s", k)
		}
	}
}

func TestOIDCController(t *testing.T) {
	for k, v := range oidcEnv(t) {
		t.Setenv(k, v)
	}
	if ValidateCredentialMode() != nil || CredentialSource() != "OIDC AssumeRoleWithOIDC" {
		t.Fatal("configuration")
	}
	a, err := controllerCredential()
	if err != nil {
		t.Fatal(err)
	}
	b, err := controllerCredential()
	if err != nil || a != b {
		t.Fatal("provider not shared")
	}
	if _, err := NewCAPIClient(nil, "cn-wulanchabu"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.(*oidcProvider).GetCredentials(); err == nil {
		t.Fatal("missing file accepted")
	}
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_ID", "dummy")
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET", "dummy")
	t.Setenv(tokenEnv, "")
	if _, err := NewCAPIClient(nil, "cn-wulanchabu"); err == nil || ValidateCredentialMode() == nil {
		t.Fatal("legacy fallback")
	}
	if _, err := new(alibabacloudClient).newOSSClient("", "cn-test"); err == nil {
		t.Fatal("OSS fallback")
	}
}

func TestOIDCRotation(t *testing.T) {
	c, err := readOIDC(envFunc(oidcEnv(t)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	calls := 0
	value := "initial"
	rotate := func() {
		if os.WriteFile(c.file+".new", []byte(value), 0600) != nil || os.Rename(c.file+".new", c.file) != nil {
			t.Fatal("rotate")
		}
	}
	rotate()
	p := &oidcProvider{config: c, now: func() time.Time { return now }, client: &http.Client{Transport: identityTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" ||
			r.URL.Scheme != "https" ||
			r.URL.Host != c.endpoint ||
			r.URL.Query().Get("Action") != "AssumeRoleWithOIDC" ||
			r.URL.Query().Has("OIDCToken") ||
			r.Header.Get("Authorization") != "" ||
			r.ParseForm() != nil ||
			r.PostForm.Get("OIDCToken") != value ||
			r.PostForm.Get("RoleArn") != c.role ||
			r.PostForm.Get("OIDCProviderArn") != c.provider ||
			r.PostForm.Get("RoleSessionName") != "capa-controller" ||
			r.PostForm.Get("DurationSeconds") != "3600" {
			t.Error("incorrect exchange request")
		}
		body := fmt.Sprintf(`{"Credentials":{"AccessKeyId":"id%d","AccessKeySecret":"dummy","SecurityToken":"session%d","Expiration":"%s"}}`, calls, calls, now.Add(time.Hour).Format(time.RFC3339))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	provider, err := auth.ToCredentialsProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(i int) {
		req := ecs.CreateDescribeInstancesRequest()
		if auth.Sign(req, nil, "cn-wulanchabu", provider) != nil ||
			req.QueryParams["AccessKeyId"] != fmt.Sprintf("id%d", i) ||
			req.QueryParams["SecurityToken"] != fmt.Sprintf("session%d", i) ||
			req.QueryParams["Signature"] == "" {
			t.Error("SDK signing failed")
		}
	}
	sign(1)
	value = "rotated"
	rotate()
	now = now.Add(56 * time.Minute)
	sign(1)
	now = now.Add(time.Minute)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { sign(2) })
	}
	wg.Wait()
	if calls != 2 {
		t.Fatal("duplicate exchange")
	}
	now = now.Add(time.Hour)
	if os.Remove(c.file) != nil {
		t.Fatal("remove")
	}
	if cc, err := p.GetCredentials(); err == nil || cc != nil {
		t.Fatal("stale credential")
	}
	rotate()
	sign(3)
}

func TestOIDCRedaction(t *testing.T) {
	c, _ := readOIDC(envFunc(oidcEnv(t)))
	if os.WriteFile(c.file, []byte("sensitive"), 0600) != nil {
		t.Fatal("fixture")
	}
	for _, status := range []int{200, 401, 500, 307} {
		p := &oidcProvider{config: c, now: time.Now, client: &http.Client{Transport: identityTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"Credentials":{"AccessKeyId":"sensitive","AccessKeySecret":"sensitive","SecurityToken":"sensitive"}}`))}, nil
		})}}
		if cc, err := p.GetCredentials(); err == nil || cc != nil || strings.Contains(err.Error(), "sensitive") {
			t.Error("invalid response accepted or disclosed")
		}
	}
}

func TestOIDCDeployment(t *testing.T) {
	read := func(path string) []byte {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := yaml.ToJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	merged, err := strategicpatch.StrategicMergePatch(read("../../config/manager/deployment.yaml"), read("../../docs/oidc/manager.patch.yaml"), appsv1.Deployment{})
	if err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	if err := json.Unmarshal(merged, &d); err != nil {
		t.Fatal(err)
	}
	pod := d.Spec.Template.Spec
	manager := pod.Containers[0]
	if len(manager.EnvFrom) != 0 || len(manager.VolumeMounts) != 2 || len(pod.Volumes) != 2 || pod.ServiceAccountName != "capa-controller-manager" {
		t.Fatal("unexpected merged deployment")
	}
	env := map[string]string{}
	for _, v := range manager.Env {
		env[v.Name] = v.Value
	}
	if _, err := readOIDC(envFunc(env)); err != nil {
		t.Fatal(err)
	}
}

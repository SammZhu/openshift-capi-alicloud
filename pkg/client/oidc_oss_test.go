package client

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	sdkerrors "github.com/aliyun/alibaba-cloud-sdk-go/sdk/errors"
)

func ignitionFixture(t *testing.T) (*alibabacloudClient, IgnitionStoreParams) {
	const prefix = "capi-ignition/demo/capa-workers/"
	obj := IgnitionStoreParams{Bucket: "ocp-ignition-22222222-2222-2222-2222-222222222222", RegionID: "cn-wulanchabu", Key: prefix + "worker.ign", Data: []byte("bootstrap-fixture")}
	t.Setenv("CAPA_IGNITION_BUCKET", obj.Bucket)
	t.Setenv("CAPA_IGNITION_REGION", obj.RegionID)
	t.Setenv("CAPA_IGNITION_PREFIX", prefix)
	for k, v := range oidcEnv(t) {
		t.Setenv(k, v)
	}
	if os.WriteFile(os.Getenv(tokenEnv), []byte("projection"), 0600) != nil {
		t.Fatal("fixture")
	}
	c, err := NewCAPIClient(nil, obj.RegionID)
	if err != nil {
		t.Fatal(err)
	}
	return c.(*alibabacloudClient), obj
}

func TestOIDCIgnitionRotation(t *testing.T) {
	c, obj := ignitionFixture(t)
	p := c.oidc
	now := time.Now().UTC().Truncate(time.Second)
	p.now = func() time.Time { return now }
	exchanges, puts, deletes := 0, 0, 0
	lifetime := time.Hour
	p.client.Transport = identityTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" {
			t.Fatal("insecure transport")
		}
		status, body := 200, ""
		if r.URL.Host == p.config.endpoint {
			exchanges++
			body = fmt.Sprintf(`{"Credentials":{"AccessKeyId":"dummy","AccessKeySecret":"fixture","SecurityToken":"session%d","Expiration":"%s"}}`, exchanges, now.Add(lifetime).Format(time.RFC3339))
		} else {
			if r.URL.Host != obj.Bucket+".oss-cn-wulanchabu-internal.aliyuncs.com" || r.URL.Path != "/"+obj.Key ||
				r.Header.Get("X-Oss-Security-Token") != fmt.Sprintf("session%d", exchanges) || !strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-") {
				t.Fatal("OSS request binding")
			}
			switch r.Method {
			case "PUT":
				puts++
				data, _ := io.ReadAll(r.Body)
				if string(data) != string(obj.Data) {
					t.Fatal("body")
				}
				if puts == 2 {
					now = now.Add(2 * time.Minute)
				}
			case "DELETE":
				deletes++
				status = 204
			default:
				t.Fatal("unexpected operation")
			}
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if _, err := p.GetCredentials(); err != nil {
		t.Fatal(err)
	}
	upload := func(expected int, seconds string) {
		signed, err := c.PutIgnitionObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(signed)
		if err != nil || u.Scheme != "https" || u.Query().Get("x-oss-security-token") != fmt.Sprintf("session%d", expected) ||
			u.Query().Get("x-oss-signature") == "" || u.Query().Get("x-oss-expires") != seconds || exchanges != expected {
			t.Fatal("invalid signature window")
		}
	}
	upload(1, "1800")
	now = now.Add(24 * time.Minute)
	upload(2, "1800") // crosses the safety threshold during PUT
	now = now.Add(26 * time.Minute)
	upload(3, "1800") // advance refresh before PUT
	obj.Expiry = 10 * time.Minute
	upload(3, "600")
	if c.DeleteIgnitionObject(obj) != nil || deletes != 1 || exchanges != 3 {
		t.Fatal("delete reuse")
	}
	now = now.Add(time.Hour)
	lifetime = 12 * time.Minute
	if signed, err := c.PutIgnitionObject(obj); err == nil || signed != "" || puts != 4 {
		t.Fatal("insufficient session accepted")
	}
}

func TestOIDCIgnitionBoundary(t *testing.T) {
	c, obj := ignitionFixture(t)
	calls := 0
	c.oidc.client.Transport = identityTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, fmt.Errorf("sensitive")
	})
	for _, mutate := range []func(*IgnitionStoreParams){
		func(o *IgnitionStoreParams) { o.Endpoint = "https://example.com" },
		func(o *IgnitionStoreParams) { o.RegionID = "cn-hangzhou" },
		func(o *IgnitionStoreParams) { o.Bucket += "x" },
		func(o *IgnitionStoreParams) { o.Key = "capi-ignition/foreign/capa-workers/worker.ign" },
		func(o *IgnitionStoreParams) { o.Key += "/../key.ign" },
	} {
		other := obj
		mutate(&other)
		if _, err := c.PutIgnitionObject(other); err == nil || c.DeleteIgnitionObject(other) == nil {
			t.Fatal("untrusted object")
		}
	}
	for _, ttl := range []time.Duration{-1, 59 * time.Second, 55 * time.Minute, time.Hour} {
		other := obj
		other.Expiry = ttl
		if _, err := c.PutIgnitionObject(other); err == nil {
			t.Fatal("unusable expiry")
		}
	}
	if calls != 0 {
		t.Fatal("unexpected traffic")
	}
	c.oidc.expiresAt = time.Now().Add(time.Hour)
	c.oidc.cached.AccessKeyId = "dummy"
	c.oidc.cached.AccessKeySecret = "fixture"
	c.oidc.cached.SecurityToken = "sensitive"
	if signed, err := c.PutIgnitionObject(obj); err == nil || signed != "" || strings.Contains(err.Error(), "sensitive") || calls == 0 {
		t.Fatal("upload error not redacted")
	}
	if err := c.DeleteIgnitionObject(obj); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("delete error not redacted")
	}
}

func TestOIDCIgnitionErrors(t *testing.T) {
	for _, code := range []string{"Throttling.User", "Invalid.Zone.NotEnoughResource", "sensitive"} {
		err := safeCreateError(sdkerrors.NewServerError(400, `{"Code":"`+code+`","Message":"sensitive"}`, ""))
		if strings.Contains(err.Error(), "sensitive") || isThrottlingError(err) != (code == "Throttling.User") {
			t.Fatal("unsafe retry diagnostics")
		}
		if code == "Invalid.Zone.NotEnoughResource" && err.(*sdkerrors.ServerError).ErrorCode() != code {
			t.Fatal("lost capacity classification")
		}
	}
}

func TestLegacyIgnitionOSS(t *testing.T) {
	for _, k := range []string{tokenEnv, providerEnv} {
		t.Setenv(k, "")
		if os.Unsetenv(k) != nil {
			t.Fatal("environment")
		}
	}
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_ID", "dummy")
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET", "fixture")
	c := new(alibabacloudClient)
	cli, err := c.newOSSClient("https://custom.example.com", "cn-test")
	if err != nil || cli.Config.Endpoint != "https://custom.example.com" {
		t.Fatal("legacy endpoint changed")
	}
	t.Setenv("ALIBABA_CLOUD_ACCESS_KEY_SECRET", "")
	t.Setenv("ALIBABACLOUD_ACCESS_KEY_SECRET", "")
	if _, err = c.newOSSClient("", "cn-test"); err == nil {
		t.Fatal("legacy key pair required")
	}
}

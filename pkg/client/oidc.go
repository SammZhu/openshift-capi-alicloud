package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth"
	"github.com/aliyun/alibaba-cloud-sdk-go/sdk/auth/credentials"
)

const (
	refreshWindow = 3 * time.Minute
	tokenEnv      = "ALIBABA_CLOUD_OIDC_TOKEN_FILE"
	providerEnv   = "ALIBABA_CLOUD_OIDC_PROVIDER_ARN"
	endpointEnv   = "ALIBABA_CLOUD_STS_ENDPOINT"
)

func oidcSelected() bool {
	_, file := os.LookupEnv(tokenEnv)
	_, provider := os.LookupEnv(providerEnv)
	return file || provider
}

type oidcConfig struct{ role, provider, file, endpoint, session, duration string }

var (
	rolePattern     = regexp.MustCompile(`^acs:ram::([0-9]{16}):role/[a-zA-Z0-9-]{1,64}$`)
	providerPattern = regexp.MustCompile(`^acs:ram::([0-9]{16}):oidc-provider/[a-zA-Z0-9._-]{1,128}$`)
	endpointPattern = regexp.MustCompile(`^sts(-vpc)?\.cn-[a-z0-9-]+\.aliyuncs\.com$`)
	sessionPattern  = regexp.MustCompile(`^[A-Za-z0-9.@_-]{2,64}$`)
)

func readOIDC(get func(string) string) (oidcConfig, error) {
	c := oidcConfig{
		role: get("ALIBABA_CLOUD_ROLE_ARN"), provider: get(providerEnv),
		file: get(tokenEnv), endpoint: get(endpointEnv),
		session:  get("ALIBABA_CLOUD_ROLE_SESSION_NAME"),
		duration: get("ALIBABA_CLOUD_ROLE_SESSION_EXPIRATION"),
	}
	for _, k := range []string{
		"ALIBABA_CLOUD_ACCESS_KEY_ID", "ALIBABA_CLOUD_ACCESS_KEY_SECRET",
		"ALIBABACLOUD_ACCESS_KEY_ID", "ALIBABACLOUD_ACCESS_KEY_SECRET",
		"ALIBABA_CLOUD_SECURITY_TOKEN", "ALIBABA_CLOUD_ECS_METADATA",
		envApsaraOrganization, envApsaraResourceGroup, envApsaraCallerSource,
	} {
		if get(k) != "" {
			return oidcConfig{}, errors.New("OIDC conflicts with legacy credentials or private cloud settings")
		}
	}
	for _, k := range apsaraEndpointEnv {
		if get(k) != "" {
			return oidcConfig{}, errors.New("OIDC does not support service endpoint overrides")
		}
	}
	role, provider := rolePattern.FindStringSubmatch(c.role), providerPattern.FindStringSubmatch(c.provider)
	if len(role) == 0 || len(provider) == 0 || role[1] != provider[1] {
		return oidcConfig{}, errors.New("OIDC requires same-account role and provider ARNs")
	}
	if !filepath.IsAbs(c.file) || filepath.Clean(c.file) != c.file || c.file == "/" {
		return oidcConfig{}, errors.New("OIDC requires an absolute projected token path")
	}
	if !endpointPattern.MatchString(c.endpoint) || (get(envApsaraScheme) != "" && !strings.EqualFold(get(envApsaraScheme), "https")) {
		return oidcConfig{}, errors.New("OIDC requires a regional China STS hostname and HTTPS")
	}
	if c.session == "" {
		c.session = "capa-controller"
	}
	if c.duration == "" {
		c.duration = "3600"
	}
	seconds, err := strconv.Atoi(c.duration)
	if !sessionPattern.MatchString(c.session) || err != nil || seconds < 900 || seconds > 3600 || strconv.Itoa(seconds) != c.duration {
		return oidcConfig{}, errors.New("invalid OIDC session name or duration")
	}
	return c, nil
}

// Reconciles construct new service clients. Share one rotating identity across them.
var controllerIdentity struct {
	sync.Mutex
	provider *oidcProvider
}

func controllerCredential() (auth.Credential, error) {
	if !oidcSelected() {
		return resolveCredential(), nil
	}
	c, err := readOIDC(os.Getenv)
	if err != nil {
		return nil, err
	}
	controllerIdentity.Lock()
	defer controllerIdentity.Unlock()
	p := controllerIdentity.provider
	if p == nil || p.config != c {
		p = &oidcProvider{config: c, now: time.Now, client: &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
		controllerIdentity.provider = p
	}
	return p, nil
}

// ValidateCredentialMode checks configuration only. The first signed call exchanges the token.
func ValidateCredentialMode() error {
	if !oidcSelected() {
		return nil
	}
	_, err := readOIDC(os.Getenv)
	return err
}

type oidcProvider struct {
	mu        sync.Mutex
	config    oidcConfig
	now       func() time.Time
	client    *http.Client
	cached    credentials.Credentials
	expiresAt time.Time
}

var _ credentials.CredentialsProvider = (*oidcProvider)(nil)

func (*oidcProvider) GetProviderName() string { return "oidc" }

func (p *oidcProvider) GetCredentials() (*credentials.Credentials, error) {
	return p.forWindow(refreshWindow)
}

// forWindow returns a copy. Signed URLs keep using this session even
// when a different reconcile refreshes the controller cache.
func (p *oidcProvider) forWindow(window time.Duration) (*credentials.Credentials, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.now().Add(window).Before(p.expiresAt) {
		next, expiry, err := p.exchange()
		if err != nil {
			return nil, err
		}
		p.cached = next
		if !expiry.After(p.now().Add(window)) {
			return nil, errors.New("insufficient STS lifetime for Ignition")
		}
		p.expiresAt = expiry
	}
	copy := p.cached
	return &copy, nil
}

// Match the SDK RPC form, but forbid redirect replay and never propagate
// service response bodies, token paths or transport diagnostics to events.
func (p *oidcProvider) exchange() (credentials.Credentials, time.Time, error) {
	var empty credentials.Credentials
	var zero time.Time
	c := p.config
	f, err := os.Open(c.file)
	if err != nil {
		return empty, zero, errors.New("OIDC projected token unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 65537))
	f.Close()
	token := strings.TrimSpace(string(raw))
	if err != nil || len(raw) > 65536 || token == "" {
		return empty, zero, errors.New("invalid OIDC projected token")
	}
	q := url.Values{
		"Action": {"AssumeRoleWithOIDC"}, "Format": {"JSON"},
		"Version": {"2015-04-01"}, "Timestamp": {p.now().UTC().Format(time.RFC3339)},
	}
	form := url.Values{
		"RoleArn": {c.role}, "OIDCProviderArn": {c.provider}, "OIDCToken": {token},
		"RoleSessionName": {c.session}, "DurationSeconds": {c.duration},
	}
	resp, err := p.client.PostForm("https://"+c.endpoint+"/?"+q.Encode(), form)
	if err != nil {
		return empty, zero, errors.New("OIDC STS transport failure")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return empty, zero, fmt.Errorf("OIDC STS exchange failed (HTTP %d)", resp.StatusCode)
	}
	var result struct {
		Credentials struct {
			AccessKeyId, AccessKeySecret, SecurityToken string
			Expiration                                  time.Time
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(data) > 65536 || json.Unmarshal(data, &result) != nil {
		return empty, zero, errors.New("malformed OIDC STS response")
	}
	s := result.Credentials
	if s.AccessKeyId == "" || s.AccessKeySecret == "" || s.SecurityToken == "" || !s.Expiration.After(p.now().Add(refreshWindow)) {
		return empty, zero, errors.New("incomplete or expiring OIDC STS credentials")
	}
	return credentials.Credentials{AccessKeyId: s.AccessKeyId, AccessKeySecret: s.AccessKeySecret, SecurityToken: s.SecurityToken, ProviderName: p.GetProviderName()}, s.Expiration, nil
}

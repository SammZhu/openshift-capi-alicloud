package client

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	sdkerrors "github.com/aliyun/alibaba-cloud-sdk-go/sdk/errors"
	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

const (
	ignitionDefaultTTL = 30 * time.Minute
	ignitionMargin     = 5 * time.Minute
)

var (
	dedicatedBucket = regexp.MustCompile(`^ocp-ignition-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	ignitionPrefix  = regexp.MustCompile(`^capi-ignition/[a-z0-9-]+/[a-z0-9-]+/$`)
	ignitionFile    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.ign$`)
	ignitionRegion  = regexp.MustCompile(`^cn-[a-z0-9-]+$`)
)

// Pin all CR- and status-derived destinations to operator-owned configuration.
// A custom endpoint could otherwise receive bootstrap data and an STS token.
func (p *oidcProvider) ignitionBucket(obj IgnitionStoreParams, window time.Duration) (*oss.Bucket, error) {
	prefix := os.Getenv("CAPA_IGNITION_PREFIX")
	endpoint := ossEndpointFor("", obj.RegionID)
	name, ok := strings.CutPrefix(obj.Key, prefix)
	if !ok || !ignitionPrefix.MatchString(prefix) || !ignitionFile.MatchString(name) ||
		!ignitionRegion.MatchString(obj.RegionID) || obj.RegionID != os.Getenv("CAPA_IGNITION_REGION") ||
		!dedicatedBucket.MatchString(obj.Bucket) || obj.Bucket != os.Getenv("CAPA_IGNITION_BUCKET") ||
		(obj.Endpoint != "" && obj.Endpoint != endpoint) {
		return nil, errors.New("unapproved OIDC Ignition destination")
	}
	cc, err := p.forWindow(window)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{
		Timeout: 60 * time.Second, Transport: p.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	cli, err := oss.New(endpoint, cc.AccessKeyId, cc.AccessKeySecret, oss.SecurityToken(cc.SecurityToken),
		oss.AuthVersion(oss.AuthV4), oss.Region(obj.RegionID), oss.HTTPClient(hc), oss.RedirectEnabled(false),
		oss.SetLogger(log.New(io.Discard, "", 0)))
	if err != nil {
		return nil, errors.New("cannot initialize Ignition OSS client")
	}
	b, err := cli.Bucket(obj.Bucket)
	if err != nil {
		return nil, errors.New("invalid Ignition bucket")
	}
	return b, nil
}

func (p *oidcProvider) putIgnition(obj IgnitionStoreParams) (string, error) {
	ttl := obj.Expiry
	if ttl == 0 {
		ttl = ignitionDefaultTTL
	}
	if ttl < time.Minute || ttl%time.Second != 0 || ttl >= time.Hour-ignitionMargin {
		return "", errors.New("invalid OIDC Ignition URL lifetime")
	}
	window := ttl + ignitionMargin
	b, err := p.ignitionBucket(obj, window)
	if err != nil {
		return "", err
	}
	if b.PutObject(obj.Key, bytes.NewReader(obj.Data)) != nil {
		return "", errors.New("Ignition OSS upload failed")
	}
	// Upload time counts against STS lifetime. Recheck immediately before signing.
	b, err = p.ignitionBucket(obj, window)
	if err != nil {
		return "", err
	}
	signed, err := b.SignURL(obj.Key, oss.HTTPGet, int64(ttl/time.Second))
	if err != nil {
		return "", errors.New("Ignition OSS signing failed")
	}
	return signed, nil
}

func (p *oidcProvider) deleteIgnition(obj IgnitionStoreParams) error {
	b, err := p.ignitionBucket(obj, refreshWindow)
	if err != nil {
		return err
	}
	if b.DeleteObject(obj.Key) != nil {
		return errors.New("Ignition OSS deletion failed")
	}
	return nil
}

// Sanitize before the retry logger sees the SDK error. Preserve known
// scheduling decisions without retaining the original request or response.
func safeCreateError(err error) error {
	var srv *sdkerrors.ServerError
	if errors.As(err, &srv) {
		switch code := srv.ErrorCode(); code {
		case "Invalid.Zone.NotEnoughResource", "InsufficientCapacity", "OperationDenied.NoStock",
			"Invalid.SpotStrategy.NotSupported", "Invalid.SpotPriceLimit.Exceeded":
			return sdkerrors.NewServerError(srv.HttpStatus(), `{"Code":"`+code+`"}`, "")
		}
		if isThrottlingError(err) {
			return sdkerrors.NewServerError(srv.HttpStatus(), `{"Code":"Throttling"}`, "")
		}
	}
	return errors.New("OIDC instance creation failed (details suppressed)")
}

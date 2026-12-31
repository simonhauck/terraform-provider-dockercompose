// Package registry looks up which image a tag currently points to, without
// downloading anything.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/core/remotes/docker/auth"
	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

// ErrAuthRequired means the registry does not serve the image anonymously.
// Registries answer the same way for images that do not exist.
var ErrAuthRequired = errors.New("registry requires authentication, or the image does not exist")

const (
	attempts       = 3
	requestTimeout = 30 * time.Second
	// maxTokenResponse bounds how much of a token response is read.
	maxTokenResponse = 1 << 20
)

// manifestTypes lists indexes too, so that multi-platform tags resolve to the
// digest of the index. That is the digest Docker records for a pulled tag.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// Client asks registries for tag digests. It is always anonymous.
type Client struct {
	http       *http.Client
	retryDelay time.Duration
}

// NewClient returns a Client that honors the usual proxy environment variables.
func NewClient() *Client {
	return &Client{http: &http.Client{Timeout: requestTimeout}, retryDelay: time.Second}
}

// Digest returns the digest that the tag of image currently points to.
//
// It only sends HEAD requests for the manifest: registries such as Docker Hub
// count a GET as a pull, and HEAD as a version check that is free. For the same
// reason it fails, rather than falling back to GET, if there is no digest header.
func (c *Client) Digest(ctx context.Context, image string) (string, error) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return "", fmt.Errorf("parsing image %q: %w", image, err)
	}
	tagged, ok := reference.TagNameOnly(named).(reference.Tagged)
	if !ok {
		return "", fmt.Errorf("image %q has no tag", image)
	}
	host, repo := reference.Domain(named), reference.Path(named)
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", baseURL(host), repo, tagged.Tag())

	resp, err := c.do(ctx, http.MethodHead, manifestURL, "")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // HEAD has no body
	if resp.StatusCode == http.StatusUnauthorized {
		token, err := c.anonymousToken(ctx, resp.Header, repo)
		if err != nil {
			return "", err
		}
		resp, err = c.do(ctx, http.MethodHead, manifestURL, token)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close() //nolint:errcheck // HEAD has no body
	}
	if err := checkStatus(resp, host); err != nil {
		return "", err
	}

	d, err := digest.Parse(resp.Header.Get("Docker-Content-Digest"))
	if err != nil {
		return "", fmt.Errorf("registry %s returned no valid digest: %w", host, err)
	}
	return d.String(), nil
}

// anonymousToken requests the pull token that public registries hand out
// without credentials, from the endpoint named in the 401 response.
func (c *Client) anonymousToken(ctx context.Context, header http.Header, repo string) (string, error) {
	for _, challenge := range auth.ParseAuthHeader(header) {
		if challenge.Scheme != auth.BearerAuth {
			continue
		}
		realm, err := url.Parse(challenge.Parameters["realm"])
		if err != nil || realm.Host == "" {
			return "", fmt.Errorf("registry sent an invalid token endpoint %q", challenge.Parameters["realm"])
		}
		query := realm.Query()
		if service := challenge.Parameters["service"]; service != "" {
			query.Set("service", service)
		}
		scope := challenge.Parameters["scope"]
		if scope == "" {
			scope = "repository:" + repo + ":pull"
		}
		query.Set("scope", scope)
		realm.RawQuery = query.Encode()

		resp, err := c.do(ctx, http.MethodGet, realm.String(), "")
		if err != nil {
			return "", err
		}
		defer resp.Body.Close() //nolint:errcheck // read-only
		if err := checkStatus(resp, realm.Host); err != nil {
			return "", err
		}
		var body struct {
			Token       string `json:"token"`
			AccessToken string `json:"access_token"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenResponse)).Decode(&body); err != nil {
			return "", fmt.Errorf("reading token from %s: %w", realm.Host, err)
		}
		if body.Token != "" {
			return body.Token, nil
		}
		if body.AccessToken != "" {
			return body.AccessToken, nil
		}
		return "", fmt.Errorf("token endpoint %s returned no token", realm.Host)
	}
	// Basic authentication, or a scheme we do not know: both need credentials.
	return "", ErrAuthRequired
}

// do sends a request and retries network errors and server errors.
func (c *Client) do(ctx context.Context, method, target, token string) (*http.Response, error) {
	var lastErr error
	for attempt := range attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(c.retryDelay):
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "terraform-provider-dockercompose")
		if method == http.MethodHead {
			req.Header.Set("Accept", manifestTypes)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode >= http.StatusInternalServerError {
			resp.Body.Close() //nolint:errcheck,gosec // the status is the error to report
			lastErr = fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
			continue
		}
		return resp, nil
	}
	return nil, fmt.Errorf("contacting registry: %w", lastErr)
}

func checkStatus(resp *http.Response, host string) error {
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrAuthRequired
	case http.StatusNotFound:
		return fmt.Errorf("registry %s does not have this image or tag", host)
	case http.StatusTooManyRequests:
		return fmt.Errorf("registry %s rate limit reached, try again later", host)
	default:
		return fmt.Errorf("registry %s answered %s", host, resp.Status)
	}
}

// baseURL uses plain HTTP only for loopback registries, like the Docker daemon.
func baseURL(host string) string {
	if host == "docker.io" {
		return "https://registry-1.docker.io"
	}
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	if ip := net.ParseIP(name); name == "localhost" || (ip != nil && ip.IsLoopback()) {
		return "http://" + host
	}
	return "https://" + host
}

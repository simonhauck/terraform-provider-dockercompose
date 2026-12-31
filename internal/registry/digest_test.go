package registry

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testDigest = "sha256:4fadf130c814b53a5c532e9d6090af7b61b5bb00b5766c313c5db778e2c24c7f"

// serve starts a registry on a loopback address and returns an image in it.
func serve(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://") + "/team/app:develop"
}

func testClient() *Client {
	c := NewClient()
	c.retryDelay = 0
	return c
}

func TestDigest_usesOnlyHead(t *testing.T) {
	image := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/v2/team/app/manifests/develop" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if !strings.Contains(r.Header.Get("Accept"), "image.index") {
			t.Errorf("Accept does not include indexes: %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Docker-Content-Digest", testDigest)
	})
	got, err := testClient().Digest(t.Context(), image)
	if err != nil {
		t.Fatal(err)
	}
	if got != testDigest {
		t.Errorf("digest = %q, want %q", got, testDigest)
	}
}

func TestDigest_anonymousToken(t *testing.T) {
	image := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if got := r.URL.Query().Get("scope"); got != "repository:team/app:pull" {
				t.Errorf("scope = %q", got)
			}
			if r.Header.Get("Authorization") != "" {
				t.Error("token request is not anonymous")
			}
			fmt.Fprint(w, `{"token":"anonymous"}`) //nolint:errcheck // test server
			return
		}
		if r.Header.Get("Authorization") != "Bearer anonymous" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="http://%s/token",service="test",scope="repository:team/app:pull"`, r.Host))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Docker-Content-Digest", testDigest)
	})
	got, err := testClient().Digest(t.Context(), image)
	if err != nil {
		t.Fatal(err)
	}
	if got != testDigest {
		t.Errorf("digest = %q, want %q", got, testDigest)
	}
}

func TestDigest_authRequired(t *testing.T) {
	bearer := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="http://%s/token"`, r.Host))
		w.WriteHeader(http.StatusUnauthorized)
	}
	tests := map[string]http.HandlerFunc{
		"basic auth": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
			w.WriteHeader(http.StatusUnauthorized)
		},
		"token refused": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			bearer(w, r)
		},
		"anonymous token has no access": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				fmt.Fprint(w, `{"access_token":"anonymous"}`) //nolint:errcheck // test server
				return
			}
			bearer(w, r)
		},
	}
	for name, handler := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := testClient().Digest(t.Context(), serve(t, handler))
			if !errors.Is(err, ErrAuthRequired) {
				t.Errorf("err = %v, want ErrAuthRequired", err)
			}
		})
	}
}

func TestDigest_errors(t *testing.T) {
	tests := map[string]struct {
		status int
		want   string
	}{
		"unknown tag":    {http.StatusNotFound, "does not have this image or tag"},
		"rate limited":   {http.StatusTooManyRequests, "rate limit"},
		"server error":   {http.StatusBadGateway, "502"},
		"missing digest": {http.StatusOK, "no valid digest"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			image := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tt.status) })
			_, err := testClient().Digest(t.Context(), image)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
			if errors.Is(err, ErrAuthRequired) {
				t.Error("error is wrongly reported as an authentication problem")
			}
		})
	}
}

func TestDigest_retriesServerErrors(t *testing.T) {
	calls := 0
	image := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Docker-Content-Digest", testDigest)
	})
	if _, err := testClient().Digest(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestBaseURL(t *testing.T) {
	for host, want := range map[string]string{
		"docker.io":        "https://registry-1.docker.io",
		"ghcr.io":          "https://ghcr.io",
		"localhost:5000":   "http://localhost:5000",
		"127.0.0.1:5000":   "http://127.0.0.1:5000",
		"example.com:5000": "https://example.com:5000",
	} {
		if got := baseURL(host); got != want {
			t.Errorf("baseURL(%q) = %q, want %q", host, got, want)
		}
	}
}

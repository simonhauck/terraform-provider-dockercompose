// Package registrytest runs an image registry in a container for tests, behind
// a proxy that counts manifest downloads and can start to demand credentials.
package registrytest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const manifestType = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// Registry is a running registry. Host is a loopback address, which the Docker
// daemon accepts without TLS.
type Registry struct {
	Host string

	backend       string
	manifestGets  atomic.Int64
	manifestHeads atomic.Int64
	private       atomic.Bool
}

// Start runs the registry and stops it when the test ends. It skips the test
// unless TF_ACC is set, because it needs a Docker daemon on this machine.
func Start(t *testing.T) *Registry {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1 to run tests against a Docker daemon")
	}
	ctx := t.Context()
	ctr, err := testcontainers.Run(ctx, "registry:3",
		testcontainers.WithExposedPorts("5000/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/v2/").WithPort("5000/tcp")),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := ctr.PortEndpoint(ctx, "5000/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(backend)
	if err != nil {
		t.Fatal(err)
	}

	r := &Registry{backend: backend}
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host // the registry builds upload URLs from it
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.private.Load() {
			w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(req.URL.Path, "/manifests/") {
			switch req.Method {
			case http.MethodGet:
				r.manifestGets.Add(1)
			case http.MethodHead:
				r.manifestHeads.Add(1)
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.Host = strings.TrimPrefix(server.URL, "http://")
	// Cleanups run last-in first-out, so the test's projects are gone by then.
	t.Cleanup(func() { r.removeImages(t) })
	return r
}

// removeImages removes the tags that deployments pulled from this registry.
// Its port is random, so they would otherwise pile up on the daemon.
func (r *Registry) removeImages(t *testing.T) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context()) // already cancelled when cleanups run
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	defer docker.Close() //nolint:errcheck // test cleanup
	images, err := docker.ImageList(ctx, client.ImageListOptions{
		Filters: client.Filters{}.Add("reference", r.Host+"/*"),
	})
	if err != nil {
		t.Errorf("cleanup: listing images of %s: %v", r.Host, err)
		return
	}
	for _, image := range images.Items {
		for _, tag := range image.RepoTags {
			if !strings.HasPrefix(tag, r.Host+"/") {
				continue
			}
			if _, err := docker.ImageRemove(ctx, tag, client.ImageRemoveOptions{}); err != nil {
				t.Errorf("cleanup: removing image %s: %v", tag, err)
			}
		}
	}
}

// SetPrivate makes the registry demand credentials, or stop doing so.
func (r *Registry) SetPrivate(private bool) { r.private.Store(private) }

// ManifestGets is the number of manifest downloads, which Docker Hub would
// count as pulls.
func (r *Registry) ManifestGets() int64 { return r.manifestGets.Load() }

// ManifestHeads is the number of version checks.
func (r *Registry) ManifestHeads() int64 { return r.manifestHeads.Load() }

// Push copies a public image into the registry as repo:tag.
func (r *Registry) Push(t *testing.T, docker *client.Client, source, repoTag string) {
	t.Helper()
	ctx := t.Context()
	pull, err := docker.ImagePull(ctx, source, client.ImagePullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pull.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	target := r.Host + "/" + repoTag
	if _, err := docker.ImageTag(ctx, client.ImageTagOptions{Source: source, Target: target}); err != nil {
		t.Fatal(err)
	}
	push, err := docker.ImagePush(ctx, target, client.ImagePushOptions{RegistryAuth: "e30="})
	if err != nil {
		t.Fatal(err)
	}
	if err := push.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := docker.ImageRemove(ctx, target, client.ImageRemoveOptions{}); err != nil {
		t.Fatal(err)
	}
}

// Retag points repo:to at the image of repo:from, only inside the registry.
func (r *Registry) Retag(t *testing.T, repo, from, to string) {
	t.Helper()
	get := r.request(t, http.MethodGet, repo, from, nil, "")
	r.request(t, http.MethodPut, repo, to, get.body, get.contentType)
}

type response struct {
	body        []byte
	contentType string
}

func (r *Registry) request(t *testing.T, method, repo, tag string, body []byte, contentType string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, r.backend+"/v2/"+repo+"/manifests/"+tag, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if method == http.MethodGet {
		req.Header.Set("Accept", manifestType)
	} else {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		t.Fatalf("%s %s:%s: %s: %s", method, repo, tag, resp.Status, data)
	}
	return response{data, resp.Header.Get("Content-Type")}
}

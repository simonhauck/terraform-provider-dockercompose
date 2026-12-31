package composeops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/compose/v5/pkg/api"
	"github.com/moby/moby/client"

	"github.com/simonhauck/terraform-provider-dockercompose/internal/registry"
)

// ErrImageAuthRequired means a tracked image cannot be looked up anonymously.
var ErrImageAuthRequired = registry.ErrAuthRequired

// tagDigests looks up tag digests and asks for each image only once.
type tagDigests struct {
	client *registry.Client
	cache  map[string]tagDigest
}

type tagDigest struct {
	digest string
	err    error
}

func newTagDigests() *tagDigests {
	return &tagDigests{client: registry.NewClient(), cache: map[string]tagDigest{}}
}

func (t *tagDigests) get(ctx context.Context, image string) (string, error) {
	res, ok := t.cache[image]
	if !ok {
		res.digest, res.err = t.client.Digest(ctx, image)
		if res.err != nil {
			res.err = fmt.Errorf("checking image %s for updates: %w", image, res.err)
		}
		t.cache[image] = res
	}
	return res.digest, res.err
}

// tracksTag reports whether a service's image can change in the registry
// without a change to the compose file. Digest references cannot, and images
// that are built or never pulled do not come from a registry.
func tracksTag(svc types.ServiceConfig) bool {
	if svc.Image == "" || svc.Build != nil || svc.Provider != nil {
		return false
	}
	if svc.PullPolicy == types.PullPolicyNever || svc.PullPolicy == types.PullPolicyBuild {
		return false
	}
	named, err := reference.ParseNormalizedNamed(svc.Image)
	if err != nil {
		return false
	}
	_, pinned := named.(reference.Digested)
	return !pinned
}

// CheckImageAccess returns an error wrapping ErrImageAuthRequired if a tracked
// image cannot be looked up anonymously. It ignores all other lookup failures,
// which may be temporary, and does not need a Docker host.
func CheckImageAccess(ctx context.Context, spec Spec) error {
	project, err := Load(ctx, spec)
	if err != nil {
		return err
	}
	digests := newTagDigests()
	for _, name := range project.ServiceNames() {
		svc := project.Services[name]
		if !tracksTag(svc) {
			continue
		}
		if _, err := digests.get(ctx, svc.Image); errors.Is(err, ErrImageAuthRequired) {
			return err
		}
	}
	return nil
}

// OutdatedImages returns the images whose tag points to something else in the
// registry than on the Docker host. Images the host does not have are left out,
// because compose pulls those anyway. It changes nothing.
func (e *Engine) OutdatedImages(ctx context.Context, spec Spec) ([]string, error) {
	project, err := Load(ctx, spec)
	if err != nil {
		return nil, err
	}
	digests := newTagDigests()
	var outdated []string
	for _, name := range project.ServiceNames() {
		svc := project.Services[name]
		if !tracksTag(svc) || slices.Contains(outdated, svc.Image) {
			continue
		}
		want, err := digests.get(ctx, svc.Image)
		if err != nil {
			return nil, err
		}
		found, current, err := e.imageHasDigest(ctx, svc.Image, want)
		if err != nil {
			return nil, err
		}
		if found && !current {
			outdated = append(outdated, svc.Image)
		}
	}
	return outdated, nil
}

// forcePull makes compose pull the given images even though the host has them.
// Each image is pulled once, however many services use it.
func forcePull(project *types.Project, images []string) {
	type pull struct{ image, platform string }
	done := map[pull]bool{}
	for _, name := range project.ServiceNames() {
		svc := project.Services[name]
		key := pull{svc.Image, svc.Platform}
		if !tracksTag(svc) || !slices.Contains(images, svc.Image) || done[key] {
			continue
		}
		done[key] = true
		svc.PullPolicy = types.PullPolicyAlways
		project.Services[name] = svc
	}
}

// imageDrift reports services whose containers do not run the image their tag
// points to. A failed lookup is reported as drift too, not as an error: an
// error would make every refresh fail, so tracking could not be turned off
// again and the project could not be destroyed.
func (e *Engine) imageDrift(ctx context.Context, project *types.Project, byService map[string][]api.ContainerSummary) ([]string, error) {
	digests := newTagDigests()
	var drift []string
	for _, name := range project.ServiceNames() {
		svc := project.Services[name]
		if !tracksTag(svc) || len(byService[name]) == 0 {
			continue
		}
		want, err := digests.get(ctx, svc.Image)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			drift = append(drift, fmt.Sprintf("service %s: %s", name, err))
			continue
		}
		for _, c := range byService[name] {
			current, err := e.containerHasDigest(ctx, c.ID, want)
			if err != nil {
				return nil, err
			}
			if !current {
				drift = append(drift, fmt.Sprintf("service %s container %s does not run the current image of %s (%s)", name, c.Name, svc.Image, want))
			}
		}
	}
	return drift, nil
}

func (e *Engine) containerHasDigest(ctx context.Context, id, digest string) (bool, error) {
	res, err := e.conn.Docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return false, fmt.Errorf("inspecting container %s: %w", id, err)
	}
	_, current, err := e.imageHasDigest(ctx, res.Container.Image, digest)
	return current, err
}

// imageHasDigest reports whether the host has the image, and whether it is the
// one the registry serves under digest.
func (e *Engine) imageHasDigest(ctx context.Context, image, digest string) (found, current bool, err error) {
	res, err := e.conn.Docker.ImageInspect(ctx, image)
	if errdefs.IsNotFound(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("inspecting image %s: %w", image, err)
	}
	// With the containerd image store, the ID is the registry digest itself.
	current = res.ID == digest || slices.ContainsFunc(res.RepoDigests, func(d string) bool {
		return strings.HasSuffix(d, "@"+digest)
	})
	return true, current, nil
}

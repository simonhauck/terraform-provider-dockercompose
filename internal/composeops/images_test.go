package composeops

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/simonhauck/terraform-provider-dockercompose/internal/registrytest"
)

func TestTracksTag(t *testing.T) {
	const pinned = "postgres:18-alpine@sha256:4fadf130c814b53a5c532e9d6090af7b61b5bb00b5766c313c5db778e2c24c7f"
	tests := map[string]struct {
		svc  types.ServiceConfig
		want bool
	}{
		"tag":          {types.ServiceConfig{ContainerSpec: types.ContainerSpec{Image: "postgres:18-alpine"}}, true},
		"implicit tag": {types.ServiceConfig{ContainerSpec: types.ContainerSpec{Image: "postgres"}}, true},
		"digest":       {types.ServiceConfig{ContainerSpec: types.ContainerSpec{Image: pinned}}, false},
		"never pulled": {types.ServiceConfig{ContainerSpec: types.ContainerSpec{Image: "app", PullPolicy: types.PullPolicyNever}}, false},
		"built":        {types.ServiceConfig{ContainerSpec: types.ContainerSpec{Image: "app"}, Build: &types.BuildConfig{}}, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tracksTag(tt.svc); got != tt.want {
				t.Errorf("tracksTag = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEngine_trackFloatingTags(t *testing.T) {
	t.Parallel()
	reg := registrytest.Start(t)
	engine, conn := newTestEngine(t)
	ctx := t.Context()
	reg.Push(t, conn.Docker, "busybox:1.36", "app:v1")
	reg.Push(t, conn.Docker, "busybox:1.37", "app:v2")
	reg.Retag(t, "app", "v1", "develop")

	image := reg.Host + "/app:develop"
	spec := Spec{
		Name: fmt.Sprintf("tfdc-track-%d", time.Now().UnixNano()),
		Compose: fmt.Sprintf(`
services:
  app:
    image: %[1]s
    init: true
    command: ["sleep", "3600"]
    environment:
      GREETING: ${GREETING}
  worker:
    image: %[1]s
    init: true
    command: ["sleep", "3600"]
`, image),
		Env:        map[string]string{"GREETING": "hello"},
		ProjectDir: t.TempDir(),
	}
	t.Cleanup(func() {
		// t.Context() is already cancelled when cleanups run.
		_ = engine.Destroy(context.Background(), spec, DestroyOptions{}) //nolint:usetesting
	})
	apply := func(wantOutdated ...string) {
		t.Helper()
		outdated, err := engine.OutdatedImages(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(outdated, wantOutdated) {
			t.Errorf("outdated images = %v, want %v", outdated, wantOutdated)
		}
		err = engine.Apply(ctx, spec, ApplyOptions{Wait: true, WaitTimeout: time.Minute, PullImages: outdated})
		if err != nil {
			t.Fatal(err)
		}
	}
	drift := func(track bool) []string {
		t.Helper()
		status, err := engine.Status(ctx, spec, StatusOptions{TrackFloatingTags: track})
		if err != nil {
			t.Fatal(err)
		}
		return status.Drift
	}

	apply()
	if got := drift(true); len(got) != 0 {
		t.Fatalf("after apply: want in sync, got %q", got)
	}

	// Neither checks nor applies of other changes may pull an unchanged image.
	gets, heads := reg.ManifestGets(), reg.ManifestHeads()
	spec.Env["GREETING"] = "changed"
	apply()
	drift(true)
	if got := reg.ManifestGets() - gets; got != 0 {
		t.Errorf("unchanged image: %d manifest downloads, want 0", got)
	}
	if got := reg.ManifestHeads() - heads; got != 2 {
		t.Errorf("unchanged image: %d version checks, want 2 (one per check, shared by both services)", got)
	}
	worker := containerID(t, conn, spec.Name, "worker")

	// A moved tag is drift, but only when tracking.
	reg.Retag(t, "app", "v2", "develop")
	if got := drift(false); len(got) != 0 {
		t.Errorf("untracked project reports drift: %q", got)
	}
	got := drift(true)
	if len(got) != 2 || !strings.Contains(got[0], "does not run the current image of "+image) {
		t.Errorf("want drift for both services, got %q", got)
	}

	// Applying updates every service that uses the image.
	apply(image)
	if got := drift(true); len(got) != 0 {
		t.Errorf("after update: want in sync, got %q", got)
	}
	if containerID(t, conn, spec.Name, "worker") == worker {
		t.Error("worker still runs the old container")
	}

	// A failed lookup must not break the refresh, but must block the apply.
	reg.SetPrivate(true)
	if got := drift(true); len(got) != 2 || !strings.Contains(got[0], "requires authentication") {
		t.Errorf("want authentication drift, got %q", got)
	}
	if _, err := engine.OutdatedImages(ctx, spec); err == nil {
		t.Error("OutdatedImages succeeded without access to the registry")
	}
}

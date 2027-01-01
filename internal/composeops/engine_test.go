package composeops

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/compose/v5/pkg/api"
	"github.com/moby/moby/client"

	"github.com/simonhauck/terraform-provider-dockercompose/internal/connection"
)

// newTestEngine connects to the local Docker daemon. Like acceptance tests,
// these tests only run with TF_ACC set, because they need a daemon.
func newTestEngine(t *testing.T) (*Engine, *connection.Connection) {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1 to run tests against a Docker daemon")
	}
	conn, err := connection.Local(t.Context(), connection.LocalConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() }) //nolint:errcheck // test cleanup
	engine, err := NewEngine(conn)
	if err != nil {
		t.Fatal(err)
	}
	return engine, conn
}

// engineSpec describes a small project. Test services set init, because
// without it the command runs as PID 1 and ignores SIGTERM, so every
// stop waits out the 10s timeout.
func engineSpec(t *testing.T) Spec {
	name := fmt.Sprintf("tfdc-engine-%d", time.Now().UnixNano())
	return Spec{
		Name: name,
		Compose: `
services:
  app:
    image: busybox:1.37
    init: true
    command: ["sh", "-c", "echo $$GREETING; sleep 3600"]
    environment:
      GREETING: ${GREETING}
    depends_on:
      init:
        condition: service_completed_successfully
  init:
    image: busybox:1.37
    command: ["true"]
`,
		Env:        map[string]string{"GREETING": "hello"},
		ProjectDir: t.TempDir(),
	}
}

func TestEngine_lifecycle(t *testing.T) {
	t.Parallel()
	engine, conn := newTestEngine(t)
	ctx := t.Context()
	spec := engineSpec(t)
	t.Cleanup(func() {
		// t.Context() is already cancelled when cleanups run.
		_ = engine.Destroy(context.Background(), spec, DestroyOptions{RemoveVolumes: true}) //nolint:usetesting

	})
	opts := ApplyOptions{WriteFiles: true, RemoveOrphans: true, Wait: true, WaitTimeout: 2 * time.Minute}

	if err := engine.Apply(ctx, spec, opts); err != nil {
		t.Fatal(err)
	}
	status, err := engine.Status(ctx, spec, StatusOptions{CheckFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Exists || len(status.Drift) != 0 {
		t.Fatalf("after apply: want in sync, got %+v", status)
	}
	if status.Services["app"] != "running" || status.Services["init"] != "exited (0)" {
		t.Errorf("services = %v", status.Services)
	}
	appID := containerID(t, conn, spec.Name, "app")

	// Re-applying an unchanged spec must not recreate anything.
	if err := engine.Apply(ctx, spec, opts); err != nil {
		t.Fatal(err)
	}
	if got := containerID(t, conn, spec.Name, "app"); got != appID {
		t.Error("unchanged apply recreated the app container")
	}

	// Changing an env var recreates the service that uses it.
	spec.Env["GREETING"] = "changed"
	if err := engine.Apply(ctx, spec, opts); err != nil {
		t.Fatal(err)
	}
	if got := containerID(t, conn, spec.Name, "app"); got == appID {
		t.Error("env change did not recreate the app container")
	}

	// Out-of-band changes show up as drift.
	if _, err := conn.Docker.ContainerStop(ctx, containerID(t, conn, spec.Name, "app"), client.ContainerStopOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spec.ComposePath(), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, err = engine.Status(ctx, spec, StatusOptions{CheckFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Drift) != 2 {
		t.Errorf("want 2 drift entries (stopped container, edited file), got %q", status.Drift)
	}
	if drift := strings.Join(status.Drift, "\n"); !strings.Contains(drift, "was modified:") || !strings.Contains(drift, "-edited") {
		t.Errorf("file drift has no compose diff:\n%s", drift)
	}

	// The .env file is drift too, but its contents must never be exposed.
	if err := os.WriteFile(spec.EnvPath(), []byte("GREETING='secret-value'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err = engine.Status(ctx, spec, StatusOptions{CheckFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	envDrift := strings.Join(status.Drift, "\n")
	if !strings.Contains(envDrift, ".env was modified (contents are sensitive)") {
		t.Errorf("env drift is not marked sensitive:\n%s", envDrift)
	}
	if strings.Contains(envDrift, "secret-value") {
		t.Errorf("env drift leaks the file contents:\n%s", envDrift)
	}

	if err := engine.Destroy(ctx, spec, DestroyOptions{RemoveFiles: true}); err != nil {
		t.Fatal(err)
	}
	status, err = engine.Status(ctx, spec, StatusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if status.Exists {
		t.Errorf("after destroy: project still exists: %+v", status)
	}
	if _, err := os.Stat(spec.ComposePath()); !os.IsNotExist(err) {
		t.Errorf("compose file not removed: %v", err)
	}
	if _, err := os.Stat(spec.ProjectDir); err != nil {
		t.Errorf("project dir itself must be kept: %v", err)
	}
}

func TestEngine_networksOnlyLifecycle(t *testing.T) {
	t.Parallel()
	engine, conn := newTestEngine(t)
	ctx := t.Context()
	name := fmt.Sprintf("tfdc-networks-%d", time.Now().UnixNano())
	spec := Spec{
		Name: name,
		Compose: `
networks:
  private:
    driver: bridge
`,
		AllResources: true,
		ProjectDir:   t.TempDir(),
	}
	t.Cleanup(func() {
		// t.Context() is already cancelled when cleanups run.
		_ = engine.Destroy(context.Background(), spec, DestroyOptions{RemoveFiles: true}) //nolint:usetesting
	})
	opts := ApplyOptions{WriteFiles: true, Wait: true, WaitTimeout: 30 * time.Second}

	if err := engine.Apply(ctx, spec, opts); err != nil {
		t.Fatal(err)
	}
	status, err := engine.Status(ctx, spec, StatusOptions{CheckFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Exists || len(status.Drift) != 0 {
		t.Fatalf("after apply: want in sync, got %+v", status)
	}
	if len(status.Services) != 0 {
		t.Errorf("services = %v, want none", status.Services)
	}
	networkID := projectNetworkID(t, conn, spec.Name, "private")

	// Removing the network out of band shows up as drift and is repaired.
	if _, err := conn.Docker.NetworkRemove(ctx, networkID, client.NetworkRemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	status, err = engine.Status(ctx, spec, StatusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Drift) != 1 || !strings.Contains(status.Drift[0], "network") {
		t.Errorf("want network drift, got %q", status.Drift)
	}
	if err := engine.Apply(ctx, spec, opts); err != nil {
		t.Fatal(err)
	}
	projectNetworkID(t, conn, spec.Name, "private")

	if err := engine.Destroy(ctx, spec, DestroyOptions{RemoveFiles: true}); err != nil {
		t.Fatal(err)
	}
	status, err = engine.Status(ctx, spec, StatusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if status.Exists {
		t.Errorf("after destroy: project still exists: %+v", status)
	}
	if _, err := os.Stat(spec.ComposePath()); !os.IsNotExist(err) {
		t.Errorf("compose file not removed: %v", err)
	}
}

func containerID(t *testing.T, conn *connection.Connection, project, service string) string {
	t.Helper()
	res, err := conn.Docker.ContainerList(t.Context(), client.ContainerListOptions{
		All: true,
		Filters: client.Filters{}.
			Add("label", "com.docker.compose.project="+project).
			Add("label", "com.docker.compose.service="+service),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		names := make([]string, 0, len(res.Items))
		for _, c := range res.Items {
			names = append(names, strings.Join(c.Names, "/"))
		}
		t.Fatalf("want 1 container for %s/%s, got %v", project, service, names)
	}
	return res.Items[0].ID
}

func projectNetworkID(t *testing.T, conn *connection.Connection, project, network string) string {
	t.Helper()
	res, err := conn.Docker.NetworkList(t.Context(), client.NetworkListOptions{
		Filters: client.Filters{}.
			Add("label", "com.docker.compose.project="+project).
			Add("label", "com.docker.compose.network="+network),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		names := make([]string, 0, len(res.Items))
		for _, n := range res.Items {
			names = append(names, n.Name)
		}
		t.Fatalf("want 1 network for %s/%s, got %v", project, network, names)
	}
	return res.Items[0].ID
}

// createNetwork creates a network outside compose and removes it with the test.
func createNetwork(t *testing.T, conn *connection.Connection, name string, labels map[string]string) string {
	t.Helper()
	res, err := conn.Docker.NetworkCreate(t.Context(), name, client.NetworkCreateOptions{Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Docker.NetworkRemove(context.Background(), res.ID, client.NetworkRemoveOptions{}) //nolint:usetesting
	})
	return res.ID
}

// createVolume creates a volume outside compose and removes it with the test.
func createVolume(t *testing.T, conn *connection.Connection, name string, labels map[string]string) {
	t.Helper()
	if _, err := conn.Docker.VolumeCreate(t.Context(), client.VolumeCreateOptions{Name: name, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Docker.VolumeRemove(context.Background(), name, client.VolumeRemoveOptions{}) //nolint:usetesting
	})
}

// resourceSpec declares one network and one volume with the given names.
func resourceSpec(t *testing.T, project, network, volume string) Spec {
	return Spec{
		Name: project,
		Compose: fmt.Sprintf(`
services:
  app:
    image: busybox:1.37
    init: true
    command: ["sleep", "3600"]
    networks: [net]
    volumes: ["data:/data"]
networks:
  net:
    name: %q
volumes:
  data:
    name: %q
`, network, volume),
		ProjectDir: t.TempDir(),
	}
}

func TestEngine_adoptsUnlabelledResources(t *testing.T) {
	t.Parallel()
	engine, conn := newTestEngine(t)
	ctx := t.Context()
	name := fmt.Sprintf("tfdc-adopt-%d", time.Now().UnixNano())
	// Registered first, so they are removed after the project's containers.
	createNetwork(t, conn, name+"-net", nil)
	createVolume(t, conn, name+"-data", nil)
	spec := resourceSpec(t, name, name+"-net", name+"-data")
	t.Cleanup(func() {
		_ = engine.Destroy(context.Background(), spec, DestroyOptions{}) //nolint:usetesting
	})

	if err := engine.Apply(ctx, spec, ApplyOptions{WriteFiles: true, Wait: true, WaitTimeout: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	status, err := engine.Status(ctx, spec, StatusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Exists || len(status.Drift) != 0 {
		t.Fatalf("after apply: want in sync, got %+v", status)
	}

	// `compose down` leaves both behind; they must not keep the project alive.
	if err := engine.Destroy(ctx, spec, DestroyOptions{}); err != nil {
		t.Fatal(err)
	}
	status, err = engine.Status(ctx, spec, StatusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if status.Exists || len(status.Drift) != 0 {
		t.Errorf("after destroy: want gone without drift, got %+v", status)
	}
}

func TestEngine_resourcesWithoutKeyLabel(t *testing.T) {
	t.Parallel()
	engine, conn := newTestEngine(t)
	name := fmt.Sprintf("tfdc-nokey-%d", time.Now().UnixNano())

	// Nothing has the declared names. The network name is an ID prefix of
	// another network, which NetworkInspect also matches.
	otherID := createNetwork(t, conn, name+"-other", nil)
	missing := resourceSpec(t, name, otherID[:32], name+"-data")
	status, err := engine.Status(t.Context(), missing, StatusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"network " + otherID[:32] + " is missing", "volume " + name + "-data is missing"}
	if status.Exists || !slices.Equal(status.Drift, want) {
		t.Errorf("want %q and not existing, got %+v", want, status)
	}

	// Older compose wrote the project label only: that is the project's own.
	labels := map[string]string{api.ProjectLabel: name}
	for _, kind := range []string{"network", "volume"} {
		spec := Spec{
			Name:         name,
			Compose:      fmt.Sprintf("%ss:\n  res:\n    name: %s-%s\n", kind, name, kind),
			AllResources: true,
			ProjectDir:   t.TempDir(),
		}
		if kind == "network" {
			createNetwork(t, conn, name+"-network", labels)
		} else {
			createVolume(t, conn, name+"-volume", labels)
		}
		status, err := engine.Status(t.Context(), spec, StatusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !status.Exists || len(status.Drift) != 0 {
			t.Errorf("%s with project label: want in sync, got %+v", kind, status)
		}
	}
}

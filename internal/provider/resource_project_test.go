package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/moby/moby/client"

	"github.com/simonhauck/terraform-provider-dockercompose/internal/registrytest"
)

// projectConfig deploys one service. Test services set init, because
// without it the command runs as PID 1 and ignores SIGTERM, so every
// stop waits out the 10s timeout.
func projectConfig(name, dir, greeting string) string {
	return fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  compose = yamlencode({
    services = {
      app = {
        image   = "busybox:1.37"
        init    = true
        command = ["sh", "-c", "echo $$GREETING; sleep 3600"]
        environment = { GREETING = "$${GREETING}" }
      }
    }
  })
  env = {
    GREETING = %[3]q
  }
}
`, name, dir, greeting)
}

func networksOnlyConfig(name, dir string, allResources bool) string {
	allResourcesArg := ""
	if allResources {
		allResourcesArg = "all_resources = true"
	}
	return fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  %[3]s
  compose = yamlencode({
    networks = {
      private = { driver = "bridge" }
    }
  })
}
`, name, dir, allResourcesArg)
}

func testProjectName() string {
	return fmt.Sprintf("tfacc-%d", time.Now().UnixNano())
}

func TestAccProject_lifecycle(t *testing.T) {
	name := testProjectName()
	dir := t.TempDir()
	address := "dockercompose_project.test"

	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: projectConfig(name, dir, "hello"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("id"), knownvalue.StringExact(name)),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("drift"), knownvalue.Null()),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("services"), knownvalue.MapExact(map[string]knownvalue.Check{
						"app": knownvalue.StringExact("running"),
					})),
				},
				Check: func(*terraform.State) error {
					env, err := os.ReadFile(filepath.Join(dir, ".env"))
					if err != nil {
						return err
					}
					if string(env) != "GREETING='hello'\n" {
						return fmt.Errorf(".env = %q", env)
					}
					return nil
				},
			},
			// Changing env updates in place.
			{
				Config: projectConfig(name, dir, "changed"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(address, plancheck.ResourceActionUpdate),
					},
				},
			},
			// Stopping a container out of band shows up as drift.
			{
				PreConfig: func() {
					stopService(t, name, "app")
				},
				Config:             projectConfig(name, dir, "changed"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			// Applying again repairs it.
			{
				Config: projectConfig(name, dir, "changed"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("services"), knownvalue.MapExact(map[string]knownvalue.Check{
						"app": knownvalue.StringExact("running"),
					})),
				},
			},
			// A hand-edited compose file shows the changed lines as drift.
			{
				PreConfig: func() {
					editComposeFile(t, filepath.Join(dir, "compose.yaml"), "busybox:1.37", "busybox:1.36")
				},
				Config:             projectConfig(name, dir, "changed"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue(address, tfjsonpath.New("drift")),
					},
				},
			},
			// Applying the unchanged config restores the file and clears drift.
			{
				Config: projectConfig(name, dir, "changed"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("drift"), knownvalue.Null()),
				},
			},
			// Import reads compose and env back from the mirrored files.
			{
				ResourceName:      address,
				ImportState:       true,
				ImportStateId:     name,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccProject_networksOnly(t *testing.T) {
	name := testProjectName()
	dir := t.TempDir()
	address := "dockercompose_project.test"

	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: networksOnlyConfig(name, dir, true),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("all_resources"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue(address, tfjsonpath.New("services"), knownvalue.MapSizeExact(0)),
				},
				Check: func(*terraform.State) error {
					if got := projectNetworkNames(t, name); len(got) != 1 {
						return fmt.Errorf("project networks = %v, want one", got)
					}
					return nil
				},
			},
			// Removing the network out of band shows up in the next plan.
			{
				PreConfig:          func() { removeProjectNetwork(t, name, "private") },
				Config:             networksOnlyConfig(name, dir, true),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			// Applying again recreates it.
			{
				Config: networksOnlyConfig(name, dir, true),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("services"), knownvalue.MapSizeExact(0)),
				},
			},
		},
	})
}

// A network and volume that exist by name without compose labels are reused by
// compose, so the plan after apply (checked by the framework) must be empty.
func TestAccProject_adoptedResources(t *testing.T) {
	name := testProjectName()
	address := "dockercompose_project.test"
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker.Close() }) //nolint:errcheck // test cleanup
	config := fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  compose = yamlencode({
    services = {
      app = {
        image    = "busybox:1.37"
        init     = true
        command  = ["sleep", "3600"]
        networks = ["net"]
        volumes  = ["data:/data"]
      }
    }
    networks = { net = { name = "%[1]s-net" } }
    volumes  = { data = { name = "%[1]s-data" } }
  })
}
`, name, t.TempDir())

	resource.ParallelTest(t, resource.TestCase{
		PreCheck: func() {
			if _, err := docker.NetworkCreate(t.Context(), name+"-net", client.NetworkCreateOptions{}); err != nil {
				t.Fatal(err)
			}
			// Cleanups run after the framework has destroyed the project.
			t.Cleanup(func() {
				_, _ = docker.NetworkRemove(context.Background(), name+"-net", client.NetworkRemoveOptions{}) //nolint:usetesting
			})
			if _, err := docker.VolumeCreate(t.Context(), client.VolumeCreateOptions{Name: name + "-data"}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = docker.VolumeRemove(context.Background(), name+"-data", client.VolumeRemoveOptions{}) //nolint:usetesting
			})
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("drift"), knownvalue.Null()),
				},
			},
		},
	})
}

func TestAccProject_networksOnlyNeedsAllResources(t *testing.T) {
	name := testProjectName()

	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      networksOnlyConfig(name, t.TempDir(), false),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`all_resources`),
			},
		},
	})
}

// A failed update must stay visible until an apply succeeds: the next plan
// retries it, or repairs the project after the configuration was reverted.
func TestAccProject_failedUpdateIsPlannedAgain(t *testing.T) {
	const (
		good = `image = "busybox:1.37"`
		// Nothing listens on this port, so the pull fails without a network.
		unpullable = `image = "localhost:1/missing:latest"`
		unhealthy  = good + `
        healthcheck = { test = ["CMD", "false"], interval = "1s", retries = 1 }`
	)
	address := "dockercompose_project.test"
	expect := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, action)}}
	}

	for _, tt := range []struct {
		name       string
		broken     string
		writeFiles bool
	}{
		{"unpullable image", unpullable, true},
		{"unpullable image without files", unpullable, false},
		{"unhealthy service", unhealthy, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := testProjectName()
			dir := t.TempDir()
			config := func(service string) string {
				return fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  write_files = %[3]t
  compose = yamlencode({
    services = {
      app = {
        init    = true
        command = ["sleep", "3600"]
        %[4]s
      }
    }
  })
}
`, name, dir, tt.writeFiles, service)
			}
			deployFails := regexp.MustCompile(`Cannot deploy compose project`)

			resource.ParallelTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: config(good)},
					{Config: config(tt.broken), ExpectError: deployFails},
					// Also after a refresh, the failure is not forgotten.
					{Config: config(tt.broken), PlanOnly: true, ExpectNonEmptyPlan: true},
					{Config: config(tt.broken), ExpectError: deployFails},
					// Reverting has to repair whatever the failed update left behind.
					{Config: config(good), ConfigPlanChecks: expect(plancheck.ResourceActionUpdate)},
					{Config: config(good), ConfigPlanChecks: expect(plancheck.ResourceActionNoop)},
				},
			})
		})
	}
}

// Terraform hides only the env values that are marked as sensitive, including
// strings built from them. Planning is enough, so no container is started.
func TestAccProject_envSensitivity(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

variable "password" {
  type      = string
  default   = "hunter2"
  sensitive = true
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  compose = yamlencode({
    services = { app = { image = "busybox:1.37" } }
  })
  env = {
    LEVEL    = "info"
    PASSWORD = var.password
    URL      = "postgres://app:${var.password}@db/app"
  }
}
`, testProjectName(), t.TempDir()),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						expectSensitiveEnv{"dockercompose_project.test", map[string]any{"PASSWORD": true, "URL": true}},
					},
				},
			},
		},
	})
}

// expectSensitiveEnv checks exactly which env values a plan hides.
// plancheck.ExpectSensitiveValue cannot assert that a value is shown.
type expectSensitiveEnv struct {
	address string
	want    map[string]any
}

func (e expectSensitiveEnv) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, rc := range req.Plan.ResourceChanges {
		if rc.Address != e.address {
			continue
		}
		sensitive, _ := rc.Change.AfterSensitive.(map[string]any)
		if got := sensitive["env"]; !reflect.DeepEqual(got, e.want) {
			resp.Error = fmt.Errorf("sensitive env values = %v, want %v", got, e.want)
		}
		return
	}
	resp.Error = fmt.Errorf("%s is not in the plan", e.address)
}

func TestAccProject_unknownEnvAtPlan(t *testing.T) {
	name := testProjectName()
	dir := t.TempDir()

	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// The secret only becomes known during apply, as with a
				// password generated in the same run.
				Config: fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "terraform_data" "secret" {
  input = "generated"
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  compose = yamlencode({
    services = {
      app = {
        image       = "busybox:1.37"
        init        = true
        command     = ["sleep", "3600"]
        environment = { SECRET = "$${SECRET}" }
      }
    }
  })
  env = {
    SECRET = terraform_data.secret.output
  }
}
`, name, dir),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue("dockercompose_project.test", tfjsonpath.New("config_hash")),
					},
				},
			},
		},
	})
}

func TestAccProject_invalidComposeFailsAtPlan(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "test" {
  name        = "invalid"
  project_dir = "/tmp/invalid"
  compose     = "services:\n  app:\n    imagee: busybox\n"
}
`,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Invalid compose project`),
			},
		},
	})
}

func TestAccProject_trackFloatingTags(t *testing.T) {
	reg := registrytest.Start(t)
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker.Close() }) //nolint:errcheck // test cleanup
	reg.Push(t, docker, "busybox:1.36", "app:v1")
	reg.Push(t, docker, "busybox:1.37", "app:v2")
	reg.Retag(t, "app", "v1", "develop")

	name := testProjectName()
	dir := t.TempDir()
	address := "dockercompose_project.test"
	config := func(arg string) string {
		return fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  %[3]s
  compose = yamlencode({
    services = {
      app = {
        image   = "%[4]s/app:develop"
        init    = true
        command = ["sleep", "3600"]
      }
    }
  })
}
`, name, dir, arg, reg.Host)
	}
	const track = "track_floating_tags = true"
	expect := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, action)}}
	}

	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config(track)},
			{Config: config(track), ConfigPlanChecks: expect(plancheck.ResourceActionNoop)},
			// The tag moves: the next apply updates, and the one after is clean.
			{
				PreConfig:        func() { reg.Retag(t, "app", "v2", "develop") },
				Config:           config(track),
				ConfigPlanChecks: expect(plancheck.ResourceActionUpdate),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(address, tfjsonpath.New("drift"), knownvalue.Null()),
				},
			},
			{Config: config(track), ConfigPlanChecks: expect(plancheck.ResourceActionNoop)},
			// The registry starts to demand credentials: a clear error ...
			{
				PreConfig:   func() { reg.SetPrivate(true) },
				Config:      config(track),
				ExpectError: regexp.MustCompile(`Image registry requires authentication`),
			},
			// ... that turning tracking off resolves.
			{Config: config(""), ConfigPlanChecks: expect(plancheck.ResourceActionUpdate)},
			{Config: config(""), ConfigPlanChecks: expect(plancheck.ResourceActionNoop)},
			// Turning it on again fails during plan.
			{
				Config:      config(track),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Image registry requires authentication`),
			},
		},
	})
}

func TestAccProject_trackFloatingTagsProviderDefault(t *testing.T) {
	reg := registrytest.Start(t)
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker.Close() }) //nolint:errcheck // test cleanup
	reg.Push(t, docker, "busybox:1.36", "app:v1")
	reg.Push(t, docker, "busybox:1.37", "app:v2")
	reg.Retag(t, "app", "v1", "develop")

	name := testProjectName()
	dir := t.TempDir()
	address := "dockercompose_project.test"
	config := func(providerArg, projectArg string) string {
		return fmt.Sprintf(`
provider "dockercompose" {
  %[3]s
  local {}
}

resource "dockercompose_project" "test" {
  name        = %[1]q
  project_dir = %[2]q
  %[4]s
  compose = yamlencode({
    services = {
      app = {
        image   = "%[5]s/app:develop"
        init    = true
        command = ["sleep", "3600"]
      }
    }
  })
}
`, name, dir, providerArg, projectArg, reg.Host)
	}
	const on, off = "track_floating_tags = true", "track_floating_tags = false"
	expect := func(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, action)}}
	}

	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config("", "")},
			// Off by default: a moved tag changes nothing.
			{
				PreConfig:        func() { reg.Retag(t, "app", "v2", "develop") },
				Config:           config("", ""),
				ConfigPlanChecks: expect(plancheck.ResourceActionNoop),
			},
			// The provider setting reaches a project that already exists.
			{Config: config(on, ""), ConfigPlanChecks: expect(plancheck.ResourceActionUpdate)},
			{Config: config(on, ""), ConfigPlanChecks: expect(plancheck.ResourceActionNoop)},
			// The project's own setting wins.
			{Config: config(on, off)},
			{
				PreConfig:        func() { reg.Retag(t, "app", "v1", "develop") },
				Config:           config(on, off),
				ConfigPlanChecks: expect(plancheck.ResourceActionNoop),
			},
		},
	})
}

func TestDriftSummary(t *testing.T) {
	got := driftSummary([]string{
		"service app has no container",
		"/srv/app/compose.yaml was modified:\n--- /srv/app/compose.yaml (host)\n+++ /srv/app/compose.yaml (desired)",
	})
	want := "service app has no container; /srv/app/compose.yaml was modified"
	if got != want {
		t.Errorf("driftSummary = %q, want %q", got, want)
	}
}

func stopService(t *testing.T, project, service string) {
	t.Helper()
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close() //nolint:errcheck // test helper
	res, err := docker.ContainerList(t.Context(), client.ContainerListOptions{
		Filters: client.Filters{}.
			Add("label", "com.docker.compose.project="+project).
			Add("label", "com.docker.compose.service="+service),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Items {
		if _, err := docker.ContainerStop(t.Context(), c.ID, client.ContainerStopOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func editComposeFile(t *testing.T, path, old, replacement string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	modified := strings.Replace(string(data), old, replacement, 1)
	if modified == string(data) {
		t.Fatalf("%s does not contain %q", path, old)
	}
	if err := os.WriteFile(path, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}
}

func projectNetworkNames(t *testing.T, project string) []string {
	t.Helper()
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close() //nolint:errcheck // test helper
	res, err := docker.NetworkList(t.Context(), client.NetworkListOptions{
		Filters: client.Filters{}.Add("label", "com.docker.compose.project="+project),
	})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(res.Items))
	for _, n := range res.Items {
		names = append(names, n.Name)
	}
	return names
}

func removeProjectNetwork(t *testing.T, project, network string) {
	t.Helper()
	docker, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close() //nolint:errcheck // test helper
	res, err := docker.NetworkList(t.Context(), client.NetworkListOptions{
		Filters: client.Filters{}.
			Add("label", "com.docker.compose.project="+project).
			Add("label", "com.docker.compose.network="+network),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("want one network for %s/%s, got %d", project, network, len(res.Items))
	}
	if _, err := docker.NetworkRemove(t.Context(), res.Items[0].ID, client.NetworkRemoveOptions{}); err != nil {
		t.Fatal(err)
	}
}

// TestAccProject_exampleComposeFile plans the documented compose-file example,
// so the example keeps loading as the provider evolves.
func TestAccProject_exampleComposeFile(t *testing.T) {
	composeFile, err := filepath.Abs("../../examples/resources/dockercompose_project/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	resource.ParallelTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "dockercompose" {
  local {}
}

resource "dockercompose_project" "app" {
  name    = "app"
  compose = file(%q)
  env = {
    DB_PASSWORD = "secret"
  }
}
`, composeFile),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectKnownValue("dockercompose_project.app", tfjsonpath.New("project_dir"), knownvalue.StringExact("/opt/dockercompose/app")),
					},
				},
			},
		},
	})
}

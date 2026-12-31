# Tracking floating tags is opt-in, and checks never pull

A tag such as `develop` or `18-alpine` can point to a new image while the compose file stays the same. The provider then planned no change, and compose did not pull because the host already had an image with that tag.

`track_floating_tags = true` on a `dockercompose_project` makes the provider follow the tags of all its services. A tag can move and a digest cannot, so pinning an image by digest is how a single service opts out. There is no per-service list.

The provider block has a setting of the same name, which is the default for projects that do not set it. It is resolved whenever it is used and not written to the state, so changing it applies to existing projects right away.

Both default to `false`, like `docker compose up`. With `true`, an unrelated change could restart a database, and projects with private or host-only images would fail. We can reconsider this once registry authentication exists.

"Floating" is a convention that registries do not expose, so the provider checks every tag that is not pinned by digest. Exact versions are included on purpose: some publishers rebuild them, for example for base image patches.

## How it works

- **Checks use `HEAD` requests for the manifest**, sent by the machine running Terraform. Docker Hub counts a manifest `GET` as a pull but a `HEAD` as a free version check. We do not use the Docker Engine's distribution endpoint, because it downloads the manifest, and we never fall back to `GET`.
- **Only a changed image is pulled**, on apply, by setting compose's pull policy for that image in memory.
- **The lookup is part of the refresh, and a moved tag is drift** ([ADR 0005](0005-explicit-drift.md)). Terraform plans a second time during apply, so a digest looked up while planning could differ between the two and fail with "inconsistent final plan".
- **The exact digest is not pinned.** If the tag moves between plan and apply, apply deploys the newer image.

We did not reuse `pull_policy: always`. Compose pulls on every apply with it, even if nothing changed, and giving it an extra meaning would surprise people who know Compose.

## Failed lookups

A failed lookup during refresh is reported as drift, not as an error. Refresh uses the settings in the state, so an error there would also block turning tracking off or destroying the project. The apply repeats the lookup before it touches the host, and fails if it still does not work. A deployment therefore never succeeds with an unchecked image, and other resources in the same workspace are not blocked.

If an image needs authentication, the plan already fails when tracking is turned on or the project changes.

## Registry authentication (not implemented)

Lookups are anonymous. An image that needs credentials gives an error that says so. Registries answer the same way for a missing image, so the error mentions both.

If private registries become relevant, the intended design is a provider-level block:

```terraform
provider "dockercompose" {
  registry_auth {
    address  = "ghcr.io"
    username = "someone"
    password = var.ghcr_token
  }
}
```

- It belongs to the provider, like the SSH credentials ([ADR 0002](0002-pure-go-ssh-dialer.md)): it stays in memory, is not stored in the state, and works on Terraform Cloud runners.
- The same credentials must serve both the lookup and the pull. Today a pull uses the Docker configuration of the machine running Terraform, if there is one, and the lookup does not.
- Credentials are sent only for images of the matching `address`.
- Adding the block changes nothing for existing configurations.

We would not read `~/.docker/config.json` on the Docker host. It often points to a credential helper that the provider cannot run, and it would make a deployment depend on a manual `docker login`.

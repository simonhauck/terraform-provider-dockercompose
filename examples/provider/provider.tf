# Remote Docker host over SSH. The key comes from another resource or remote
# state and stays in memory: no key file, no ssh binary.
provider "dockercompose" {
  ssh {
    host        = hcloud_server.app.ipv4_address
    user        = "deploy"
    private_key = tls_private_key.deploy.private_key_openssh
    host_key    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI..."
  }
}

# Follow floating image tags such as "develop" or "18-alpine" in all projects.
# A project can opt out with track_floating_tags = false.
provider "dockercompose" {
  alias               = "tracking"
  track_floating_tags = true
  local {}
}

# Docker daemon on the machine running Terraform (DOCKER_HOST or the default socket).
provider "dockercompose" {
  alias = "local"
  local {}
}

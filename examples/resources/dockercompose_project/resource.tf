resource "random_password" "db" {
  length = 32
}

# Compose content as native HCL. Outputs of other resources can be used
# directly, including values only known during apply.
resource "dockercompose_project" "inline" {
  name = "app-inline"

  compose = yamlencode({
    services = {
      db = {
        image   = "postgres:17-alpine"
        restart = "unless-stopped"
        environment = {
          POSTGRES_PASSWORD = "$${DB_PASSWORD}"
          TZ                = "$${TIMEZONE}"
        }
        volumes = ["./data:/var/lib/postgresql/data"]
      }
    }
  })

  # Plans show TIMEZONE and hide DB_PASSWORD, because random_password marks its
  # result as sensitive. Wrap other secrets in sensitive().
  env = {
    TIMEZONE    = "Europe/Berlin"
    DB_PASSWORD = random_password.db.result
  }
}

# The same project kept in a regular compose.yaml next to this file. Tools
# that understand compose files, such as Renovate, can then update the image
# tags. Use file(), not templatefile(): ${DB_PASSWORD} is interpolated by
# compose from env.
resource "dockercompose_project" "from_file" {
  name    = "app-from-file"
  compose = file("${path.module}/compose.yaml")

  env = {
    DB_PASSWORD = random_password.db.result
  }
}

# A compose file without services. all_resources keeps the networks that no
# service references, like `docker compose --all-resources up`.
resource "dockercompose_project" "networks_only" {
  name          = "networks-only"
  all_resources = true

  compose = yamlencode({
    networks = {
      private = {
        driver = "bridge"
      }
    }
  })
}

# Follow a floating tag: when "develop" points to a new image in the registry,
# the next plan shows an update. The image is only pulled if it changed. Pin an
# image by digest (image:tag@sha256:...) to keep it out of this.
resource "dockercompose_project" "floating_tag" {
  name                = "app-develop"
  track_floating_tags = true

  compose = yamlencode({
    services = {
      app = {
        image   = "ghcr.io/example/app:develop"
        restart = "unless-stopped"
      }
    }
  })
}

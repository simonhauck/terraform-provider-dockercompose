# Changelog

## [0.4.0](https://github.com/simonhauck/terraform-provider-dockercompose/compare/v0.3.1...v0.4.0) (2027-01-01)


### ⚠ BREAKING CHANGES

* env is no longer sensitive as a whole. Before upgrading, wrap secrets that Terraform does not mark in sensitive(), such as variables without sensitive = true and secrets written directly in the configuration. Do not use random_id for secrets, use random_password or random_bytes.

### Features

* show env changes in plans ([#28](https://github.com/simonhauck/terraform-provider-dockercompose/issues/28)) ([90b6a20](https://github.com/simonhauck/terraform-provider-dockercompose/commit/90b6a20b995ea71c391eab8c67afcc0e39b211d5))

## [0.3.1](https://github.com/simonhauck/terraform-provider-dockercompose/compare/v0.3.0...v0.3.1) (2027-01-01)


### Bug Fixes

* find networks and volumes that only match by name ([#22](https://github.com/simonhauck/terraform-provider-dockercompose/issues/22)) ([270c1ba](https://github.com/simonhauck/terraform-provider-dockercompose/commit/270c1badbb5cb114018ae6fe5534cedd1ef04566))

## [0.3.0](https://github.com/simonhauck/terraform-provider-dockercompose/compare/v0.2.0...v0.3.0) (2027-01-01)


### Features

* follow floating image tags with track_floating_tags ([#17](https://github.com/simonhauck/terraform-provider-dockercompose/issues/17)) ([4b8700b](https://github.com/simonhauck/terraform-provider-dockercompose/commit/4b8700bc55c00549802adcb502cf63f3c66aa199))


### Bug Fixes

* plan a failed update again ([#18](https://github.com/simonhauck/terraform-provider-dockercompose/issues/18)) ([3bab98c](https://github.com/simonhauck/terraform-provider-dockercompose/commit/3bab98cdc371643a4ffa1378012c8505a34f7755))

## [0.2.0](https://github.com/simonhauck/terraform-provider-dockercompose/compare/v0.1.0...v0.2.0) (2026-11-22)


### Features

* manage networks-only projects and show detailed drift ([#13](https://github.com/simonhauck/terraform-provider-dockercompose/issues/13)) ([0fab764](https://github.com/simonhauck/terraform-provider-dockercompose/commit/0fab764ffbe62c0622553136ea6e027a125523f4))

## 0.1.0 (2026-11-19)


### Features

* add dockercompose_project resource and local provider block ([#3](https://github.com/simonhauck/terraform-provider-dockercompose/issues/3)) ([d5eb864](https://github.com/simonhauck/terraform-provider-dockercompose/commit/d5eb864e2f788c806a3667107bcf24e750268421))
* add local connection and in-process compose engine ([#2](https://github.com/simonhauck/terraform-provider-dockercompose/issues/2)) ([b7aa076](https://github.com/simonhauck/terraform-provider-dockercompose/commit/b7aa076fb532e75988186a5752c9e3ce6007d19e))
* add ssh connection with in-memory keys ([#4](https://github.com/simonhauck/terraform-provider-dockercompose/issues/4)) ([92810c7](https://github.com/simonhauck/terraform-provider-dockercompose/commit/92810c7eec7f8337ea5fdce71db3a215e09db668))
* Create initial git ignore ([4d7ee59](https://github.com/simonhauck/terraform-provider-dockercompose/commit/4d7ee594782457729e56e1676059bacbe1d04a7f))

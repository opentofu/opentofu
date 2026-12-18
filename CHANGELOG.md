The v1.14.x release series is supported until **February 1 2028**.

## 1.14.0 (Unreleased)

UPGRADE NOTES:

- We are no longer producing official builds for 32-bit CPU architectures (`*_386` and `*_arm` platforms). ([#4530](https://github.com/opentofu/opentofu/pull/4530))

    If you are currently relying on our official releases of OpenTofu on one of these platforms then you will need to migrate to running OpenTofu on a 64-bit CPU architecture (`*_amd64` or `*_arm64` platforms) before upgrading from OpenTofu v1.13.

    Third parties may continue to offer their own OpenTofu builds targeting platforms that we don't officially support. This only affects the official packages published directly by the OpenTofu project in this repository's release artifacts.

- Official builds for macOS on Intel CPUs are ending. v1.14 is the last release series that will include them. ([#4743](https://github.com/opentofu/opentofu/issues/4743))

    If you use the official OpenTofu packages on an Intel Mac, plan to move to macOS on Apple Silicon (`darwin_arm64`) or to another OS that still supports Intel CPUs, such as Linux, before upgrading past the v1.14 series.

    Third parties may continue to offer their own OpenTofu builds targeting platforms that we don't officially support. This only affects the official packages published directly by the OpenTofu project in this repository's release artifacts.

- `provider_meta` blocks in `terraform` blocks are now just silently ignored by OpenTofu, behaving as if they were not declared at all. ([#4600](https://github.com/opentofu/opentofu/pull/4600))

ENHANCEMENTS:

- `tofu plan` no longer prints iterative warnings for multiple resources but instead it shows one warning with all of the affected resources. ([#4201](https://github.com/opentofu/opentofu/issues/4201))
- `tofu providers mirror`: The generated JSON index files now include `use_mirror_credentials: true` for each archive entry, so that consumers using the generated mirror as a network mirror automatically get credential forwarding. ([#4314](https://github.com/opentofu/opentofu/issues/4314))
- `mock_provider` now supports the `source` argument that can get a file or directory with specific provider overrides ([#4532](https://github.com/opentofu/opentofu/pull/4532))
- For provider installation, registry and network mirror sources can now optionally forward authentication credentials to the package download URL if the server explicitly opts in. Previously the package download requests were always made without any credentials. ([#4584](https://github.com/opentofu/opentofu/issues/4584))
- `tofu test` now supports the `error_message` as optional in `assert` blocks ([#4642](https://github.com/opentofu/opentofu/pull/4642))
- Module outputs now support specifying their type. ([#4645](https://github.com/opentofu/opentofu/pull/4645))
- The `tofu` cli will now read `*.tfrc` file to load its configuration from system standard directories. ([#4624](https://github.com/opentofu/opentofu/pull/4624))
- `override_data`/`override_resource` blocks may override non-computed fields in tofu test. ([#4777](https://github.com/opentofu/opentofu/pull/4777))
- `tofu version` now includes the list of modules and their versions. ([#3270](https://github.com/opentofu/opentofu/issues/3270))
- Large multiline string diffing in the UI is now much more efficient. ([#4906](https://github.com/opentofu/opentofu/pull/4906))
- `tofu test` now can run against configurations containing `import` blocks and allows usage of `override_resource` to control what values are generated for the targeted resource ([#4872](https://github.com/opentofu/opentofu/pull/4872))
- A specific error code is returned when `tofu init` must be run. ([#4804](https://github.com/opentofu/opentofu/pull/4804))
- Exit code `4` is returned when `tofu init` is required for a command to run. ([#4804](https://github.com/opentofu/opentofu/pull/4804))

BUG FIXES:

- When using `moved` to migrate objects from one resource type to another, OpenTofu no longer fails when the source or destination resource type has a "resource identity" schema. ([#4712](https://github.com/opentofu/opentofu/issues/4712))
- `tofu fmt`: Fixed wrong resolution of paths when the working directory is a symlink; output now shows absolute file paths instead of giving error `Invalid file or directory path`. ([#3879](https://github.com/opentofu/opentofu/issues/3879))
- OpenTelemetry tracing support now honors the standard OpenTelemetry environment variable `OTEL_RESOURCE_ATTRIBUTES` for specifying arbitrary additional resource attribute values to be added to traces. Previously we only supported `OTEL_SERVICE_NAME` for overriding the `service.name` attribute. ([#4621](https://github.com/opentofu/opentofu/issues/4621))
- Locals in overridden modules are not evaluated anymore during `tofu test`. ([#4898](https://github.com/opentofu/opentofu/pull/4898))
- `tofu test` now fails and exits non-zero when resource cleanup fails. ([#4879](https://github.com/opentofu/opentofu/issues/4879))

BREAKING CHANGES:

- `ssh` connection for provisioners now uses `bastion_host_key` correctly instead of using the `host_key` as it did before. ([#4845](https://github.com/opentofu/opentofu/pull/4845))

## Previous Releases

For information on prior major and minor releases, refer to their changelogs:

- [v1.13](https://github.com/opentofu/opentofu/blob/v1.13/CHANGELOG.md)
- [v1.12](https://github.com/opentofu/opentofu/blob/v1.12/CHANGELOG.md)
- [v1.11](https://github.com/opentofu/opentofu/blob/v1.11/CHANGELOG.md)
- [v1.10](https://github.com/opentofu/opentofu/blob/v1.10/CHANGELOG.md)
- [v1.9](https://github.com/opentofu/opentofu/blob/v1.9/CHANGELOG.md)
- [v1.8](https://github.com/opentofu/opentofu/blob/v1.8/CHANGELOG.md)
- [v1.7](https://github.com/opentofu/opentofu/blob/v1.7/CHANGELOG.md)
- [v1.6](https://github.com/opentofu/opentofu/blob/v1.6/CHANGELOG.md)

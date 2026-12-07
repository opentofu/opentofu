The v1.13.x release series is supported until **August 1 2027**.

## 1.13.13 (Unreleased)

BUG FIXES:
- Rendering a plan containing updated lists now shows correctly newly added items ([#4914](https://github.com/opentofu/opentofu/pull/4914))
- Fix race condition in cross-provider resource moves when multiple instances are present. ([#4910](https://github.com/opentofu/opentofu/pull/4910))
- Properly handle retry error handling race condition in s3 native locking. ([#4911](https://github.com/opentofu/opentofu/pull/4911))
- Added warning when identities are present in resource moves as they are not yet supported. ([#4921](https://github.com/opentofu/opentofu/pull/4920))
- `oss` authentication has been updated; newly-created buckets on Alibaba Cloud are supported.

## 1.13.12

SECURITY ADVISORIES:
- Resolved [GHSA-6v8p-grxf-g7q5](https://github.com/opentofu/opentofu/security/advisories/GHSA-6v8p-grxf-g7q5)
- Resolved CVE-2026-88922 and CVE-2026-19585 ([#4920](https://github.com/opentofu/opentofu/issues/4920))
- Resolved CVE-2026-97053 ([#4958](https://github.com/opentofu/opentofu/issues/4958))

## 1.13.11

SECURITY ADVISORIES:

- `ssh` connection for provisioners now uses `bastion_host_key` correctly instead of using the `host_key` as it did before. ([#4885](https://github.com/opentofu/opentofu/pull/4885))
  - :exclamation: This change can be considered also a breaking change for those that use `host_key` and bastion configurations. Before this change `host_key` was used instead of `bastion_host_key`. If you are in a situation like that, you need to add the `bastion_host_key` configuration pointing to the same value as `host_key`.

BUG FIXES:

- Downloading metadata of a provider from a network mirror now bounds the read bytes based on the received `Content-Length` header ([#4881](https://github.com/opentofu/opentofu/pull/4881))
- Interruption during backend configuration prompt now is handled correctly. ([#4755](https://github.com/opentofu/opentofu/pull/4755))
- Fix regression in provider configuration parallelization. ([#4877](https://github.com/opentofu/opentofu/pull/4877))

## 1.13.10

SECURITY ADVISORIES:

- Upgrade Go toolchain to 1.27.4 to address GO-2026-6859, an HTTP/1 server crash due to a MaxBytesReader header race. ([#4831](https://github.com/opentofu/opentofu/pull/4831))

BUG FIXES:

- Overriding resources for indexed modules now works correctly during `tofu test`. ([#4859](https://github.com/opentofu/opentofu/pull/4859))
- Fix symbol libraries preventing plan when used in modules. ([#4816](https://github.com/opentofu/opentofu/pull/4816)
- Fix symbol libraries crash when uninitialized. ([#4861](https://github.com/opentofu/opentofu/pull/4861))

## 1.13.9

BUG FIXES:

- Fix local backend state persistence bug when the first apply crashes. ([#4811](https://github.com/opentofu/opentofu/pull/4811))

## 1.13.8

BUG FIXES:

- The `-v` short option now again works as an alias for the `version` command and `--version` option, fixing an unintended regression in v1.13.0. ([#4769](https://github.com/opentofu/opentofu/pull/4769))
- Fixed panic when provided invalid state encryption configuration. ([#4783](https://github.com/opentofu/opentofu/pull/4783))

## 1.13.7

This version was skipped due to issues in the release process.

## 1.13.6

This version was skipped due to issues in the release process.

## 1.13.5

This version was skipped due to issues in the release process.

## 1.13.4

This version was skipped due to issues in the release process.

## 1.13.3

This version was skipped due to issues in the release process.

## 1.13.2

SECURITY ADVISORIES:

- Previous versions of OpenTofu could potentially experience excessive CPU usage if connecting to an attacker-controlled HTTP2 server while installing dependencies in `tofu init`. ([#4681](https://github.com/opentofu/opentofu/pull/4681))
- Filter out compromised intermediate certificates ([#4750](https://github.com/opentofu/opentofu/pull/4750))

BUG FIXES:

- Lifecycle destroy will no longer crash when given an expression with references ([#4648](https://github.com/opentofu/opentofu/pull/4648))
- `tofu workspace select` and `tofu workspace delete` autocompletion predicts from the existing workspaces. This restores the behavior pre-v1.13 ([#4706](https://github.com/opentofu/opentofu/pull/4706))
- Combined usage of `-chdir` and `-version` flags does not show an error anymore but instead shows the version of the `tofu` binary ([#4707](https://github.com/opentofu/opentofu/pull/4707))
- Symbol libraries are now saved in plan files and no-longer prevent applying of plan files ([#4734](https://github.com/opentofu/opentofu/pull/4734))

## 1.13.1

BUG FIXES:

- `tofu show -json <planfile>` now works again when ephemeral resources are present in the configuration. ([#4623](https://github.com/opentofu/opentofu/pull/4623))
-  Ephemeral output values are now always re-evaluated during the apply phase, instead of sometimes using stale values from the planning phase. ([#4582](https://github.com/opentofu/opentofu/issues/4582))

## 1.13.0

UPGRADE NOTES:

- The "winrm" connection type for provisioners is no longer supported. ([#4012](https://github.com/opentofu/opentofu/pull/4012))

    This connection type was deprecated in OpenTofu v1.12, and now removed in v1.13. Some of the upstream libraries OpenTofu was using to implement these features are no longer maintained, so it's not viable for us to offer this anymore.

    [Modern Windows versions now support OpenSSH](https://learn.microsoft.com/en-us/windows-server/administration/openssh/openssh_install_firstuse), and so we suggest that anyone currently relying on WinRM plan to migrate to using SSH instead.


- The `base64gzip` function now generates results that are equivalent to _but not equal to_ the results from previous releases, as a result of a new optimized DEFLATE compression implementation.

    If you use this function as part of an argument to a managed resource then OpenTofu is likely to propose to update or replace the instances of that resource, depending on how the provider responds to the differing base64 data. The new compressed form should nonetheless still decompress to the same sequence of bytes.

- OpenTofu on macOS now requires macOS 13 Ventura or later. Earlier versions are no longer supported.

- OpenTofu v1.13 is the final release series that will include official builds for 32-bit CPU architectures (`*_386` and `*_arm` platforms).

    If you are currently relying on our official releases of OpenTofu on one of these platforms then we suggest that you begin planning to migrate to running OpenTofu on a 64-bit CPU architecture (`*_amd64` or `*_arm64` platforms) before the v1.13 series reaches end-of-life.

    Third parties may continue to offer their own OpenTofu builds targeting platforms that we don't officially support. This only affects the official packages published directly by the OpenTofu project in this repository's release artifacts.

- There are various minor changes to the robustness of file format and wire format parsers in the SSH client implementation used for remote provisioners.

    This may cause certain invalid input that was previously accepted to now be rejected, in an attempt to better match the expectations of other implementations of these protocols and formats.

EXPERIMENTS:

- Symbol Libraries are now available as an experimental feature ([#4052](https://github.com/opentofu/opentofu/pull/4052))

    This new feature adds the capaibility to define re-usable functions and types in hcl-lang based libraries. As this introduces a drastically different way of building modules and sharing functionality, we are looking for early feedback on the design of the language and how it integrates into OpenTofu workflows. If you are interested in this functionality, you can enable to experiment by adding the appropriate experiment to the experiments list in the language block. As it is experimental, it is subject to change before it is marked as stable and should not be relied upon in production.
- Basic linting support introduced ([#4310](https://github.com/opentofu/opentofu/issues/4310))
    
    The linting support can be enabled by using the `-lint` flag on the supported commands. By doing so, OpenTofu will run the selected linting rules against the configuration given to OpenTofu and will show warning diagnostics if any issue is found. The functionality is marked as experimental because this is just a first iteration and we want to see how users interact with it and how useful they find it.

ENHANCEMENTS:

- Windows on ARM64 is now an officially-supported platform for OpenTofu itself, though this new platform may not be supported by all available provider plugins. ([#4450](https://github.com/opentofu/opentofu/pull/4450))
- New function `convert` allows converting a given value to a specified type constraint. ([#4449](https://github.com/opentofu/opentofu/pull/4449))
- Various new functions named with the prefix `assume...` allow authors to give OpenTofu additional hints about what's expected as the final result of an unknown value, potentially allowing more information to be known during the planning phase. ([#4449](https://github.com/opentofu/opentofu/pull/4449))
- OpenTofu now uses Unicode 17 algorithms and tables for all string processing that is based on Unicode specifications. ([#4478](https://github.com/opentofu/opentofu/pull/4478))
- The `gcp_kms` encryption key provider now supports an optional `additional_authenticated_data` as part of the encryption and decryption operations. ([#4287](https://github.com/opentofu/opentofu/pull/4287))
- The `aws_kms` encryption key provider now supports an `encryption_context` field, allowing key-value string pairs to be passed to AWS KMS with every `GenerateDataKey` and `Decrypt` call. ([#4298](https://github.com/opentofu/opentofu/pull/4298))
- The `cidrsubnets` function now supports prefix extensions greater than 32 bits when the base CIDR block uses an IPv6 address. ([#4042](https://github.com/opentofu/opentofu/pull/4042))
- The `openbao` encryption key provider now accepts a new `associated_data` argument, allowing a base64-encoded value to be passed to OpenBao on every data key generation and decryption call. ([#4365](https://github.com/opentofu/opentofu/pull/4365))
- When installing provider and module packages from OCI Distribution registries, OpenTofu now tracks separate transient credentials for each repository to support registry implementations that issue repository-scoped tokens.  ([#3316](https://github.com/opentofu/opentofu/issues/3316))
- The `providers lock` command now supports the argument `-oci-mirror`. The functionality mimics that of the field `repository_template` of `oci_mirror`-block in [`provider_installation`](https://opentofu.org/docs/cli/config/config-file/#provider-installation) with the exception of using a URI template instead of a HCL one.
- `tofu plan` no longer prints the explanatory paragraph that followed the "No changes. Your infrastructure matches the configuration." message, since it only restated that message in more words. ([#4340](https://github.com/opentofu/opentofu/issues/4340))
- The `local-exec` provisioner now automatically sets the `TRACEPARENT` environment variable in child processes when OpenTelemetry tracing is active, following the W3C Trace Context specification. ([#4014](https://github.com/opentofu/opentofu/issues/4014))
- When OpenTelemetry trace collection is active, OpenTofu now copies any log lines generated by the OpenTelemetry libraries into its own debug log stream that you can activate using the `TF_LOG` environment variable. ([#4285](https://github.com/opentofu/opentofu/issues/4285))
- `errored.tfstate` is now produced if OpenTofu encounters a Go runtime panic. This file will be a partial state and is intended for aiding in recovery from a hard crash. ([#4064](https://github.com/opentofu/opentofu/pull/4064))
- On Windows systems, OpenTofu uses a heuristic to detect when it seems to be running in a legacy terminal emulator that uses a named pipe instead of a true pseudoterminal, such as with Cygwin and MSYS. This heuristic is now updated to be more reliable on recent versions of Windows that report slightly different names for those pipes. ([#4459](https://github.com/opentofu/opentofu/issues/4459))
- `tofu init` in our official releases when running on a 32-bit CPU architecture now warns about our plan to stop publishing official builds for these platforms starting in OpenTofu v1.14. ([#4018](https://github.com/opentofu/opentofu/issues/4018))
- Saved plan files now include the provider schemas needed to render the plan, so `tofu show` on a plan file no longer needs to launch the providers where possible. ([#4490](https://github.com/opentofu/opentofu/pull/4490))
- `tofu test` now supports instances in test resource overrides, including wildcards. ([#4067](https://github.com/opentofu/opentofu/pull/4067))

BUG FIXES:

- The built-in function `contains` now accepts `null` as its second argument, to test whether a collection contains any null values. ([#4043](https://github.com/opentofu/opentofu/issues/4043))
- The built-in function `merge` no longer fails when its only argument is a null value of an object type. ([#4043](https://github.com/opentofu/opentofu/issues/4043))
- The built-in function `cidrhost` no longer returns a "panic" error when called with an out-of-range host number represented in more than 64 bits. ([#4056](https://github.com/opentofu/opentofu/pull/4056))
- The built-in function `templatestring` no longer returns a "panic" error when its `vars` argument is a wholly sensitive collection; the result is marked sensitive instead. ([#4430](https://github.com/opentofu/opentofu/issues/4430))
- `tofu workspace new` now includes a hint to use `tofu workspace select` when the given workspace name already exists, instead of just reporting that it already exists. ([#4428](https://github.com/opentofu/opentofu/issues/4428))
- `tofu apply -json` now emits periodic `apply_progress` heartbeat messages for the full duration of a resource operation, instead of stopping after the first one. ([#4107](https://github.com/opentofu/opentofu/pull/4318))
- provisioner output is no longer suppressed when `-show-sensitive` is passed. ([#3927](https://github.com/opentofu/opentofu/issues/3927))
- In the `azurerm` backend's OpenID Connect authorization method, when `audience` is provided as a query parameter in the URL, it will be passed through instead of being overwritten by a default value. ([#4037](https://github.com/opentofu/opentofu/pull/4037))
- Using `-backend=false` during `tofu init` now skips reading the local encrypted state ([#4077](https://github.com/opentofu/opentofu/pull/4077))
- Fixed span error status not being set on module fetch failure path during `tofu init`, so observability tools now correctly identify failed spans. ([#4169](https://github.com/opentofu/opentofu/issues/4169))
- When using OpenTelemetry tracing, the TRACESTATE log message no longer incorrectly prints the TRACEPARENT value. ([#4168](https://github.com/opentofu/opentofu/issues/4168))
- Fix rendering of plans where a nested block's replacement is unknown. ([#4256](https://github.com/opentofu/opentofu/issues/4256))
- `removed` blocks with an invalid `from` address and a destroy provisioner now report a configuration error instead of crashing. ([#4321](https://github.com/opentofu/opentofu/pull/4321))
- `tofu plan -out` no longer fails when the plan includes a resource with `lifecycle { destroy = false }` that needs replacement, which previously errored with `invalid change action ForgetThenCreate`. ([#4324](https://github.com/opentofu/opentofu/issues/4324))
- `connection.script_path` is escaped correctly not allowing anymore additional commands to be executed on the remote host together with the script path indicated by the argument. ([#4330](https://github.com/opentofu/opentofu/pull/4330))
- `tofu plan`: Fixed Incorrect warnings produced for `tofu plan -replace=ADDR`. ([#4368](https://github.com/opentofu/opentofu/issues/4368))
- `tofu plan`: Performance improved for large depends_on chains. ([#4465](https://github.com/opentofu/opentofu/4465))
- SSH connections through an HTTP proxy now report a connection error instead of crashing when the proxy fails to answer the CONNECT request. ([#4358](https://github.com/opentofu/opentofu/issues/4358))

## Previous Releases

For information on prior major and minor releases, refer to their changelogs:

- [v1.12](https://github.com/opentofu/opentofu/blob/v1.12/CHANGELOG.md)
- [v1.11](https://github.com/opentofu/opentofu/blob/v1.11/CHANGELOG.md)
- [v1.10](https://github.com/opentofu/opentofu/blob/v1.10/CHANGELOG.md)
- [v1.9](https://github.com/opentofu/opentofu/blob/v1.9/CHANGELOG.md)
- [v1.8](https://github.com/opentofu/opentofu/blob/v1.8/CHANGELOG.md)
- [v1.7](https://github.com/opentofu/opentofu/blob/v1.7/CHANGELOG.md)
- [v1.6](https://github.com/opentofu/opentofu/blob/v1.6/CHANGELOG.md)

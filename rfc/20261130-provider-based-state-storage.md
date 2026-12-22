# Provider-based State Storage Experiment

OpenTofu inherited from its predecessor the fact that remote state storage implementations belong to so-called "backends" that are built in to the `tofu` executable itself, rather than being extensible via provider plugins as with most other functionality that interacts with remote services.

We've therefore had to be conservative in which state storage implementations we offer, because each one adds additional maintenence burden and exposure to upstream dependencies that can be exposed to security advisories. While vendors are accustomed to being able to expose their functionality to OpenTofu via providers, for state storage in particular only a few particularly-prominent vendors are supported.

This document proposes the experimental addition of a new mode of state storage based on some recently-added (and still experimental) features of the provider plugin protocol as defined by the Terraform team. What this document proposes is intended to survive into a final, non-experimental implementation as long as the relevant protocol features don't change in a significant way and we don't get significant feedback prompting a change of approach, but this is all expected to remain experimental at least until the underlying protocol is finalized and at least one provider has support for it in a stable release that's subject to some form of compatibility promise.

## State Storage Configuration

For confusing historical reasons, the mechanisms for remote state storage are currently embedded inside a broader concept called "backends", which also in theory allow different ways of running OpenTofu operations, such as running them remotely in a system which has a compatible reimplementation of the HCP Terraform API.

In practice though, there are only really two _actual_ backends in the system: "local" and "remote". All other names are really just aliases for the "local" backend with a different state storage implementation selected, instead of the default one which stores snapshots in the local filesystem.

The provider-based storage model requires a different configuration structure anyway in order to work with the new provider protocol features, so we'll take this opportunity to move away from the confusing "backend" concept and just model state storage explicitly, by introducing a new top-level `state_storage` block that is considered only when used in the root module (ignored in non-root modules):

```hcl
state_storage "aws_s3" {
  bucket = "(example only)"
}

provider "aws" {
  # ...
}
```

As with resource types, the `aws_` prefix of the state storage type specified in the label of the `state_storage` block implies that the implementation belongs to the default instance of the provider whose local name is "aws". For more complex situations where that default is unsuitable, authors can write an explicit `provider` argument in the `state_storage` block just as with resources.

Because OpenTofu needs to be able to fetch the latest state snapshot early during the planning process before performing much other work, whichever provider instance is selected as handling the state storage is subjected to an additional constraint: its configuration must include only "early-evaluation-compatible" expressions. In particular that means it's not allowed to refer to the results of any other resources in the configuration, although it is allowed to refer to root module input variables and local values derived from them. For situations where that requirement is too constraining for the _default_ instance of the provider, authors may choose to define an additional ("aliased") instance used exclusively for the `state_storage` block and therefore those constraints would apply only to the configuration of that additional instance.

For as long as provider-based state storage remains experimental, the root module must also declare its intention to use the experimental features using the usual [Language and Compatibility Settings](https://opentofu.org/docs/v1.12/language/settings/), or else the `state_storage` block and other related configuration features will be rejected as errors:

```hcl
language {
  experiments = [provider_state_storage]
}
```

## Initialization Behavior

An awkward technical challenge for provider-based state storage is that currently the `tofu init` command immediately fetches the latest state snapshot in order to find out if there are any existing resource instance objects which belong to providers that are not mentioned in either the configuration or the dependency lock file. This means that there's a chicken vs. egg problem if state storage itself requires a provider: provider installation requires the latest state snapshot, but fetching the latest state snapshot requires provider installation.

In practice though, that edge-case of a provider that appears only in the latest state snapshot is pretty rare in today's OpenTofu. It arises only if all of the following are true:

- The final managed resource handled by the provider has been removed from the configuration but is still tracked in the state. (Internally, we describe the object in the state as an "orphan" in this case.)
- The provider is one that doesn't require an explicit `provider` block, which would otherwise represent an additional reference to the provider in the configuration, and it's a provider belonging to the namespace from which providers can be selected implicitly rather than declaring it in the `required_providers` block.
- The operator has chosen not to preserve their dependency lock file between runs, and therefore there's no mention of the provider in the dependency lock file.

Variants of this situation arose quite often in early versions of OpenTofu's predecessor because it didn't yet have any mechanisms for explicitly declaring provider dependencies or marking resources that were previously declared but are no longer present. However, the modern OpenTofu language includes various ways to compensate for this. It therefore seems defensible to slightly change `tofu init`'s behavior so that it only installs providers that are mentioned in the configuration or in an existing dependency lock file. If the unlikely combination of circumstances above arises then the operator can use one or more of the following approaches to proceed:

- Add an explicit `removed` block as a "tombstone" for the resource that was previously declared, which therefore acts as a substitute for the `resource` block for the purposes of detecting that the provider is needed.
- Add a `required_providers` entry to the root module referring to the provider that the "orphan" resource instance object refers to.
- Add an empty `provider` block to the root module for the provider that the "orphan" resource instance object refers to. (Any provider which can support omitting the `provider` block can also support an empty one, by definition.)

By accepting this small amount of additional workflow friction for this unusual case, we can avoid `tofu init` needing to fetch the latest state snapshot at all: it can perform all of its work based only on the configuration and the dependency lock file, and so we can preserve our existing guarantee that `tofu init` never runs any provider plugins so that the operator always has a chance to review any new additions to the dependency lock file and handle any organizational processes such as security scanning before actually running them.

In particular, `tofu init` will consider the state storage configuration when deciding which providers are required, ensuring that the provider used for state storage will be installed and added to the dependency lock file even if no other features of that provider are being used by the current configuration.

Note though that this means that the provider-specific arguments in the `state_storage` block -- and the selected state storage type itself -- will not be checked until a subsequent command like `tofu validate` or `tofu plan` is run. If the state includes any objects belonging to providers that are not mentioned in the configuration or dependency lock file at all, `tofu plan` will fail with an error suggesting using at least one of the solutions described above and then running `tofu init` again to install that extra required provider plugin.

We'll also need a new approach to "migration" between state storage that happens as part of a normal plan and apply round, as described in the next section.

## State Migration

Due to the change of initialization behavior described in the previous section, the state storage location is effectively now handled as part of the main plan/apply workflow instead of purely as an initialization concern. Since migration of state storage from one location to another is currently handled as an initialization concern, we'll need a new approach for it here.

Taking a cue from the design of `moved` blocks, we can use a configuration-based approach where the root module records zero or more locations where state was _previously_ stored, like this:

```hcl
state_storage "aws_s3" {
  bucket = "(example only)"
}

prev_state_storage "aws_s3" {
  bucket = "(older example)"
}

# (prev_state_storage may either share the same provider instance or select its
# own, depending on the needs of the situation. In this example there is one
# instance shared between both.)
provider "aws" {
  # ...
}
```

Whenever at least one `prev_state_storage` is present, OpenTofu would use the following process to find the previous round's state snapshot at the beginning of the planning phase:

1. Configure the current `state_storage` first and attempt to read from it. If it returns a non-empty response then we assume migration is already complete and use that response as the previous run state snapshot, and this process terminates successfully without configuring or reading from any other locations.
2. Configure all of the `prev_state_storage` and attempt to read from them. If exactly one returns a non-empty response we assume it is the migration source and use its result as the previous run state snapshot, and this process terminates successfully.
3. If more than one `prev_state_storage` returns a non-empty response then this is an ambiguous situation where we cannot proceed, and so `tofu plan` fails with an error noting the source locations of all of the `prev_state_storage` blocks that returned a non-empty result, prompting the operator to delete all but the one they intend to use before proceeding.

Before attempting to read a state snapshot from each state storage OpenTofu acquires a lock using the state locking API. After a previous run state snapshot has been selected, OpenTofu retains the lock on whichever storage that snapshot came from _and_ the current `state_storage`, but releases all other locks.

Then as part of the planning phase OpenTofu would treat state migration as some additional work that needs to be planned and applied, mentioned explicitly in the plan output alongside the resource instance changes. Specifically, the plan would "remember" both the effective configuration that was used to fetch the previous run state and the effective configuration from the `state_storage` block, and then at the beginning of the apply phase if they differ OpenTofu would first lock both locations, write the refreshed state to the new `state_storage`-derived location, and then ask the previous state storage to delete its state snapshot before unlocking the (now-empty) previous location. The rest of the apply phase can then proceed as normal, writing any additional state snapshots to the `state_storage`-derived location.

As with `moved` blocks, the operator can remove the `prev_state_storage` block at any time after the migration has been completed. They might choose to retain the block in situations where the same root module is being used with multiple distinct storage locations that differ based on input variable values, and therefore a similar migration process must be applied to all of them before removing the older storage configuration blocks. Leaving `prev_state_storage` in the configuration is relatively harmless because these blocks become completely inert as soon as there's a non-empty state snapshot at the `state_storage` location.

## Multiple Workspaces

The state storage protocol defined by the Terraform team continues to support multiple workspaces, although it refers to them as "states" instead.

Therefore the multiple-workspace features controlled by the `tofu workspace ...` subcommands will continue to behave as before, determining the list of available workspace based on the provider plugin API instead of the internal state storage implementation.

## Provider Plugin Protocol

Since the protocol itself is defined by the Terraform team rather than the OpenTofu team we won't explore it in detail here, but for reference (to help us notice and react to any changes made later) it includes the following operations at the time of drafting:

- `ValidateStateStoreConfig`: Given a state storage type name (like `aws_s3` in the earlier examples) and a value representing the configuration, return zero or more diagnostics related to it. We would use this as part of validation, against an unconfigured provider plugin.
- `ConfigureStateStore`: Given the same information as `ValidateStateStoreConfig`, prepare the state storage for use. We would use this after the main provider configuration using `ConfigureProvider`, and before all of the subsequent operations.
- `GetStates`: List the names of all of the workspaces ("states") known to the configured state storage.
- `LockState` and `UnlockState`: Acquire and release the lock on a specific workspace.
- `ReadStateBytes` and `WriteStateBytes`: Read and write the actual opaque state data for a specific workspace.
- `DeleteState`: Tell the state storage to completely delete a specific workspace.

The operations used after configuration correspond directly to those in the state manager interface used internally within OpenTofu, and so our existing subsystems that interact with state snapshots should be able to use provider-based storage with little or no modifications once the state storage has been successfully configured.

## State Encryption

OpenTofu supports optional encryption of state snapshots. That is currently handled as an independent concern because state storage implementations are expected to just store arbitrary bytes rather than making assumptions about the shape of the data, and that remains true of the provider-based state storage protocol tool: `ReadStateBytes` and `WriteStateBytes` both represent a snapshot as an arbitrary byte array.

Therefore we should not need to change anything about the state encryption features in order to implement provider-based state storage, although if a specific state storage implementation in a provider _does_ try to make assumptions about the shape of the stored data -- for example, attempting to translate it into a different storage format -- then that particular implementation will likely not function correctly when state encryption is enabled. Neither OpenTofu nor Terraform guarantee anything about compatibility of their state snapshot formats between versions even when encryption is not enabled, so such an implementation would be incorrect.

## Future Considerations

### Removing the Built-in State Storage Implementations

Ideally we'd like to reach an end-state where existing state storage implementations, such as the one accessible through a `backend "s3"` block, are no longer in the OpenTofu codebase at all so that the `tofu` executable no longer needs to link in the various large vendor SDKs those are implemented in terms of.

This is out of scope for the initial proposal while provider-based state storage is experimental. A later proposal which calls for stabilizing these features should define some way for existing configurations using `backend` blocks to continue working despite implicitly depending on some sort of external provider plugin. It remains to be seen whether the existing providers that would most naturally offer the corresponding state storage implementations will do so in a compatible enough way to be used directly; we may instead choose to publish some special immediately-deprecated providers that exist only to be hard-coded as the backward compatibility mechanism for each of the previously-supported backend names, while still encouraging authors to switch to using the modern implementations in the "real" upstream providers, and just freeze them at whatever functionality they have at that point.

The subsequent proposal must also presumably define some way to migrate from a `backend`-based state storage to a `state_storage`-based state storage, ideally building on the mechanism defined in [State Migration](#state-migration) above. If `backend` blocks end up being treated as just an alias for a `state_storage` block referring to a hard-coded implementation in a specific provider then we may be able to just use that mechanism directly by describing how to adapt the `backend` block into an equivalent `prev_state_storage` block, but we'll wait to decide that until we're finalizing the functionality in case experiment feedback causes us to change the migration behavior in the meantime.

`backend "remote"` and `backend "local"` are both likely to remain built-in for the foreseeable future because they are _actual_ backend implementations rather than just state storages, and there's no plugin protocol defined for that concept right now. A future proposal will hopefully discuss some way to factor out the "remote" backend and the `cloud` block functionality into a separate plugin too, so that we can shed the upstream dependencies we carry just for those relatively-rarely-used features (since they are in the codebase primarily to support HCP Terraform, which is not relevant to OpenTofu) and have only those who actually want to use them pay the additional costs of installing and using the plugin.

### Granular State Storage

The prototype in [opentofu/opentofu#2723](https://github.com/opentofu/opentofu/pull/2723) considered a possible future situation where state is stored in a different way where each object is independently lockable and writable, instead of the entire state being a single data structure that must always be locked, read, and updated wholesale.

That approach is not viable to implement with the currently-specified protocol for provider-based state storage, so if we decide to pursue something like that in future we will need to define a new protocol for it. At that point we can design the protocol in such a way that OpenTofu can discover dynamically whether a specified state storage implementation wants to use either the single-blob or granular protocol, so that we can continue to use the same `state_storage` block type and the different protocol is treated as an implementation detail rather than as a user-facing difference.

### Heirarchical State Storage

We've also previously discussed the idea of extending [Granular State Storage](#granular-state-storage) to allow declaring that a child module should store its state in a different location than its caller does, as an aid to further decomposition of larger configurations.

That is _far_ outside the scope of this proposal, but previous ideas about that involved somehow declaring the child state storage inside the `module` block for the module instances it relates to, and that approach seems compatible with what's proposed here if we assume that the nested module-call-specific configuration would have the same internal shape as a top-level `state_storage` block.

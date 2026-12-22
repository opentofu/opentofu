# Signals, Triggers, and Actions

This document proposes some new building blocks for the OpenTofu language which first generalize some mechanisms that were already in the language to make them more composable and flexible, and then build on those generalizations to offer some entirely-new capabilities.

The three main features described in this proposal are:

- [Signals](#signals): Plan-time-only boolean flags representing the outcomes of various planning decisions.
- [Triggers](#triggers): Language features that react to signals to influence other downstream planning decisions.
- [Actions](#actions): A new resource mode representing operations that don't fit well into the "create, read, update, delete" model used for managed resources, activated using triggers.

These concepts are introduced in this order because the examples for later concepts include uses of the earlier ones, and so if you'd prefer to start with complete examples you may prefer to start with actions and work backwards, whereas those who wish to read the description of a concept before seeing it used may prefer to start with signals and read forwards.

## Signals

"Signal" is a new type of value in the OpenTofu language. It's effectively a boolean value that is encapsulated so that it can only be used in limited ways during the planning phase, which in turn means that uses of signals can create edges in the resource instance graph (used by the planning engine) without forcing comparable edges in the execution graph (used by the applying engine) so that these specialized features can cause the execution graph shape to differ from the resource instance graph shape in arbitrary ways.

During the planning phase each signal is either "active", "inactive", or "unknown". [Triggers](#triggers), as described in the next section, take signals and check whether they are active in order to make other decisions during the planning phase. Signals can also be passed through input variables, output values, and local values for composition purposes.

Outside of the planning phase, signals are just inert placeholders that have no meaning at all. Only the planning engine is allowed to check the status of a signal, and so signals are not allowed in any context that is evaluated outside of the planning phase. In particular, they are never valid in resource or provider configuration arguments.

The main way to create a signal value is to call one of the special signal-creating functions:

- `changing(MANAGED_RESOURCE_INSTANCE_ADDR)` returns a signal that is active if the specified managed resource instance is planned to change in any way in this round, or inactive otherwise.
- `creating`, `deleting` and `updating` have the same signature as `changing` but activate only if the proposed action is in the associated category. For example, a "create then delete" action activates both `creating` and `deleting`.
- `executing(ACTION_RESOURCE_INSTANCE_ADDR)` returns a signal that is active if the specified [action](#actions) resource instance is planned to be executed in this round.

Notice that we do not normally allow expressions in the configuration to rely on the action planned for a resource instance, because the "desired state" is not allowed to depend on the prior state. The "signal" type exists as a compromise to allow module authors to "talk about" these situations for the purpose of defining rules about how the actions for different resource instances should interact, without allowing the module to directly access the planned action and derive any part of the desired state from it.

A value of type "signal" can also be created implicitly by type conversion from values of certain other types:

- A `bool` value implicitly converts to signal by mapping `true` to active, `false` to inactive, and unknown to unknown.

    This conversion exists mainly for composition purposes so that module authors don't feel pressured to offer both signal-based and boolean-value-based equivalents of the same features, but a signal constructed in this way cannot rely on any information that would not normally be available to arbitrary expressions in the OpenTofu language.

    Because signals are meaningful only during the planning phase, it's allowed to convert an _ephemeral_ boolean value into a _non-ephemeral_ signal value: the usual concern that an ephemeral value is allowed to change between plan and apply doesn't matter here, because the signal's value is irrelevant during the apply phase.

- A list, set, or tuple of elements that are signals (or can be converted to signals by recursively applying these rules) implicitly converts to a signal that is active if at least one of the inner signals is active, unknown if at least one of the inner signals is unknown, or inactive otherwise. An empty list, set, or tuple converts to a signal that is inactive.

    This conversion exists to avoid the need for specialized aggregate types or aggregate functions for signals and again for composition so that module authors can just accept a single signal and let callers pass either a single signal value or a composite one converted from a collection. Using the normal aggregate types makes it possible to use existing language features like `for` expressions and "splat" expressions to dynamically construct composite signals.

- A null value of either unknown type or bool type implicitly converts to an inactive signal.

    This exists to allow using `null` as a placeholder for a signal that isn't needed without forcing triggers to define their own separate rules for null vs. dynamically-inactive signals.

In type constraints the signal type is represented by the keyword `signal`. For example, an input variable which accepts a signal -- which is effectively an indirect [trigger](#triggers) offered by a module -- can be declared like this:

```hcl
variable "invalidate_cache_when" {
  type = signal
}
```

Because signals are just values of a special type, it's also valid to include them as part of larger complex types:

```hcl
variable "caches" {
  type = map(object({
    size_gb         = number
    invalidate_when = optional(signal)
  }))
}
```

## Triggers

A "trigger" is an any argument (or "meta-argument") that takes a signal as its value and causes some other behavior to occur if that signal is active -- typically influencing which action is to be selected for whatever object the trigger is associated with. OpenTofu already has the `replace_triggered_by` meta-argument for managed resources which is _effectively_ a special-cased trigger. The concept of "triggers" is a generalization of that idea.

The first "trigger" is therefore a new lifecycle meta-argument called `replace_when`, which has similar meaning to `replace_triggered_by` but which expects a value that can convert to a signal rather than the special "microsyntax" the current feature uses:

```hcl
resource "example" "example" {
  # ...

  lifecycle {
    replace_when = creating(aws_instance.example)
  }
}
```

This example uses the `creating` function described earlier in [Signals](#signals) to produce a signal that is active whenever the planned action for `aws_instance.example` is to create or replace it. It would also be valid to use a list, set, or tuple of signals in that argument to describe more complicated situations, due to the automatic type conversion behavior for the `signal` type.

The planning engine would check whether the `replace_when` signal is active as part of planning `example.example` and force its action to be one of the replace actions, instead of no-op or update, if the signal is active.

The naming convention for positive trigger arguments is for them to have the suffix `_when`, which implies that the given value is expected to be a signal whose active state triggers whatever verb appears before that suffix.

We can also define negative trigger arguments which cause something to happen only if the signal is _inactive_, in which case the argument name should have the suffix `_unless`. This is true for `unchanged_unless`, which is a signal-based alternative to `ignore_changes`:

```hcl
resource "example" "example" {
  # ...

  lifecycle {
    # An "update" or "replace" for example.example can only be planned if
    # aws_instance.example already has a planned change.
    unchanged_unless = changing(aws_instance.example)
  }
}
```

Because trigger meta-arguments are evaluated only during the planning phase, their dependencies are ignored for the purposes of deciding the relationships in the execution graph. In both of the above examples, `example.example`'s apply-time actions would depend on the actions for `aws_instance.example` only if some other part of the `example.example` configuration refers to some part of `aws_instance.example`. This is helpful because the execution graph often contains "reverse" dependency edges whenever deletion actions are present, which is (for example) why destroy-time provisioners are very limited in what they are allowed to refer to: normal expression references are very likely to cause cyclic dependencies due to the "deletion" action of one object depending on the "create" or "update" action of another. Making signals and triggers planning-exclusive avoids this sort of conflict while still allowing for flexible composition.

Any part of an input variable that expects type `signal` is also effectively a "trigger" as far as the caller of the module is concerned, although OpenTofu itself doesn't treat them in any special way aside from the type conversion behavior. It's the module author's responsibility to then propagate that signal value into a trigger argument of something else defined inside the module, so that as usual the module author can decide what subset of functionality to expose in the module's own abstraction. We would document the convention that module authors should use the `_when` or `_unless` suffix when naming signal-typed attributes, but we would not attempt to force that convention by raising an error. (Perhaps this would be a reasonable case for a built-in linting rule, as a compromise, so that those who choose to intentionally eschew the convention can simply disable the relevant rule; that decision is outside the scope of this proposal.)

Trigger arguments in blocks that support dynamic expansion using arguments like `for_each` are allowed to use the usual symbols `each.key`, `each.value`, and `count.index` to potentially vary which signal is selected on a per-instance basis.

## Actions

"Action" is a new resource mode -- in addition to the current "managed", "data", and "ephemeral" modes -- used for awkward operations that are non-idempotent and that need to be triggered based on arbitrary rules rather than by automatic direct comparision to a prior state.

```hcl
action "aws_lambda_invoke" "example" {
  function_name = aws_lambda_function.example.function_name
  payload = jsonencode({
    instance_id = aws_instance.example.id
    # ...
  })

  lifecycle {
    execute_when = creating(aws_instance.example)
  }
}
```

An `action` block defines an action resource. As with the blocks for declaring resources of other modes, the first label is the type of action to declare -- in this case, `aws_lambda_invoke` belonging to the `hashicorp/aws` provider -- and the second label is a module-local unique name to use when referring to this action resource.

The `function_name` and `payload` arguments shown here are part of the schema defined by the `hashicorp/aws` provider for this specific action resource type. It's up to the provider to validate the values provided for these arguments. Ephemeral values are not allowed, because providers expect to be able to pre-check the configuration during the planning phase and have it remain consistent during the apply phase.

As usual, `lifecycle` is a container for various meta-arguments handled by OpenTofu itself, which includes the following action-specific meta-argument:

* `execute_when`: The [trigger](#triggers) used to decide whether this action will planned for execution during the apply phase.

    If the given signal is inactive then the action block is completely inert aside from having its configuration validated by the provider. If the signal is active then the planning engine will include an operation to execute the action during the apply phase, ordered based on the expression-based dependencies of the resource just as with other resource modes. If the signal is unknown then all instances of the action resource have their planning deferred, and therefore anything that depends on them is also deferred.
    
    The dependencies of the `execute_when` trigger itself _do not_ contribute to the apply-time order of operations, making it possible to use signals related to the deletion of something without causing dependency cycles during the apply phase. If an apply-time dependency on something mentioned in the trigger is important and there isn't already a natural reference to that object elsewhere in the action resource configuration then an author can refer directly to the relevant signal in the `depends_on` meta-argument, thereby creating a dependency on whatever the signal was derived from.

In addition to this action-specific meta-argument, action resources also support the usual `for_each`, `count`, `enabled`, `depends_on` and `provider` meta arguments that all resource modes share, with their usual meanings.

An action instance is mentioned in an expression using a sequence like `action.aws_lambda_invoke.example`. In a normal value context the result of such a reference is an object representing the arguments and results of the action, as with other resource modes. As usual, when `for_each` or `count` are used the value is instead either an object or tuple of such objects representing all of the declared instances.

The following is a more complex example showing how a shared module can expose a trigger as part of its own abstraction and then map it to the functionality of an underlying provider:

```hcl
variable "caches" {
  type = map(object({
    size_gb         = number
    invalidate_when = optional(signal)
  }))
}

resource "example_cache" "example" {
  for_each = var.caches

  size_gb = each.value.size_gb
  # ...
}

action "example_invalidate_cache" "example" {
  for_each   = var.caches

  cache_id = example_cache.example.id
  # ...

  lifecycle {
    # The caller of the module gets to decide what signal to provide here,
    # so they can e.g. trigger it based on the deployment of whatever backend
    # this cache is acting as a frontend for, without this module needing to
    # know any details about what kind of thing that is.
    execute_when = each.value.invalidate_when
  }
}
```

### Action Execution as a Planning Option

As an alternative to relying on the configuration-based `execute_when` trigger, operators may directly execute an action using the `-execute=ADDR` command line option, specifying the absolute address of the action resource instance to execute:

```shellsession
$ tofu plan -execute=action.aws_lambda_invoke.example
```

The presence of such an option effectively forces the action for the specified instance to be "execute", regardless of the signals specified in `execute_when` (if any). This is analogous to how `-replace=ADDR` tells OpenTofu to force a managed resource instance to be given one of the "replace" actions if it would otherwise have been "update" or "no-op".

### Managed-resource-tethered Actions

We've seen with the long-standing "provisioners" feature that a relatively common use for arbitrary non-idempotent operations is a one-time run of some sort of configuration management system to prepare a general-purpose compute object (e.g. and EC2 instance) to perform a more specific function.

To improve the ergonomics of that common situation, this proposal also includes a more specialized application of actions that are "managed-resource-tethered", meaning that they are declared and behave as part of the lifecycle of a specific managed resource rather than being independently-triggerable resources. This is effectively a direct replacement for provisioners using the "actions" protocol features.

```hcl
resource "aws_instance" "example" {
  # ...

  lifecycle {
    post_create_action "aws_lambda_invoke" {
      # ...
    }
    pre_delete_action "aws_lambda_invoke" {
      # ...
    }
  }
}
```

A `post_create_action` corresponds to a provisioner with `when = create` (the default), while `pre_delete_action` corresponds to `when = destroy`. If multiple tethered actions are associated with the same event then they are performed sequentially in the same order they are declared in. The failure of a `post_create_action` causes its associated object to be automatically marked as "tainted" to reflect that it was not completely configured.

The content of these blocks follows the same structure as for top-level `action` blocks, but managed-resource-tethered actions do not have their own identity outside of the managed resource instance they are associated with and do not support an arbitrary `execute_when` trigger because their trigger is instead implied to be related to the planned action of the associated managed resource instance. There is no way to access the results of a managed-resource-tethered action, because they are assumed to be one-shot actions relying instead on the properties of the managed resource instance they belong to.

As with `provisioner` blocks, it's valid to use the special `self` symbol to refer to the managed resource instance the action is being executed on behalf of. A `pre_delete_action` is _only_ allowed to refer to `self`, for the same reasons as why `when = destroy` provisioners are similarly restricted.

Managed-resource-tethered actions are intended only for actions that are tightly coupled to the lifecycle of the instances of whatever managed resource they are declared within. Standalone actions supporting arbitrary triggers should instead be declared as top-level action resources. Although the example above showed using `aws_lambda_invoke` just like the examples in earlier sections, in practice it's more likely for managed-resource-tethered actions to be related to configuration management systems such as Ansible, or lower-level actions that run arbitrary shell commands on the local system or over SSH, in which case the action configuration is likely to include a means to directly connect to the associated object.

### Provider Protocol for Actions

OpenTofu currently exclusively uses the Terraform-defined provider plugin protocol, and so action resources shall be implemented using the relevant features of that protocol.

Specifically that means:

- The set of available action resource types and their schemas appear as part of the `GetProviderSchema` response and the `GetMetadata` response, just as for other resource modes.
- `ValidateActionConfig` on an unconfigured provider tests whether the configuration for an action resource instance is valid and returns diagnostics about it.
- `PlanAction` is called on a configured provider during the planning phase to perform any additional dynamic validation that requires a configured provider and to give the provider an opportunity to indicate that the action must be deferred for provider-specific reasons.
- `InvokeAction` is called on a configured provider during the apply phase to actually finally perform the action.

Note that in Terraform's protocol actions are not allowed to return results that can then be used elsewhere in the configuration: there is no analog to "computed" attributes as we see in other resource modes. This proposal calls for OpenTofu to treat actions just like other resource modes and support computed attributes _in principle_, even though when interacting with providers based on Terraform's protocol there will effectively never be any computed attributes and the object representation of an action resource instance will always just be the given configuration exactly.

A future OpenTofu-specific provider protocol may then choose to extend action resource types with the possibility of returning results in the usual way. If so, the design for that should also include some way to "upgrade" some previously-returned results that were stored in the prior state so that future rounds can rely on the most-recently-produced result if the action is not being triggered, even if the schema for the action has changed in the meantime. The design for these extensions is beyond the scope of this proposal, aside from us leaving room in the design for it to be added in future without making breaking changes to the language.

### Differences from Terraform's "Actions"

HashiCorp Terraform already offers a feature called "actions" which relies on the same provider protocol features, but the proposal in this document intentionally differs from Terraform's in the following ways:

- Terraform uses an unusual declaration syntax for action resources that differs from its other resource modes and seems intended to resemble the "component" syntax from the HCP Terraform Stacks language. This proposal instead follows OpenTofu's usual conventions for resource declarations, because nothing else in OpenTofu resembles the Terraform's Stack language "component" syntax and so their design would be very alien in OpenTofu.

    In particular, in Terraform the provider-specified configuration arguments appear inside a nested block called `config`, whereas for OpenTofu they are directly inside the `action` block. That does have the advantage that for Terraform meta-arguments now exist in a completely separate namespace from the provider-specified arguments, whereas for OpenTofu we'd effectively be reserving the usual top-level meta-argument names like `lifecycle`, `depends_on`, `for_each` and `count` and so in the unlikely event that a provider uses one of those names for one of its own arguments an author would need to use the special "escaping blocks" syntax to write that argument. For any new meta-arguments we introduce we would nest them inside the `lifecycle` block as usual, avoiding any additional conflicts.

- Terraform does not have any equivalent of the "signal" and "trigger" concepts introduced in this proposal, and instead uses a model where managed resources directly specify which actions their lifecycle should trigger.

    This means that in Terraform there is a tighter coupling between a managed resource and its associated actions. This proposal uses the more "provisioner-inspired" managed-resource-tethered actions to meet the use-cases where that coupling is useful -- thereby arguably making the authoring experience simpler for that situation -- while using signals and triggers to completely decouple the two resource modes for the more general case where an action is activated by a combination of factors or when it's declared independently of what should trigger it.

- OpenTofu's action resource instances are executed either zero or one times per round. Terraform instead potentially executes them multiple times if multiple triggers are active in a specific round.

    Both approaches are defensible in principle, but the approach proposed here is arguably more similar to other resource modes and thus easier to understand based on experience with other features, and managed-resource-tethered actions offer the provisioner-like "separate execution for each instance of a resource" that appears to be the most common case for multiple triggers using a more straightforward declaration syntax.

- OpenTofu's "action" resources behave just like other resource modes for dependency-resolution purposes: during planning we derive the resource instance graph from the expression graph, and then derive the execution graph from the resource instance graph and planning results.

    Terraform instead seems to use a more specialized model where the triggering arguments in the managed resources imply the apply-time ordering. That does admittedly permit some additional control over ordering, but introduces additional complexity in the interaction between action-specific ordering and the ordering of other resource instance modes whenever an action resource refers to a non-action resource as part of its configuration.

    This proposal aims to make the ordering easier for operators to understand by being consistent with other resource modes, at the expense of offering the managed-resource-tethered actions as a special case for situations where it's important to bind directly to the lifecycle of a managed resource instance because the action directly modifies the associated object in some way.

- OpenTofu's "action" resource declarations don't support the special symbol `caller` that refers to whatever resource instance object caused the action to be triggered. Instead, top-level actions should refer directly to their dependencies using the usual resource reference syntax, and managed-resource-tethered actions can use the existing `self` symbol in the same way as for provisioners.

    The `caller` symbol seems tricky to use because the type of object produced by that symbol changes depending on what type of resource instance triggered it, and when executing an action based on planning options that value is null. Any configuration that wants to use this in a more complicated way than the OpenTofu design supports using managed-resource-tethered actions would need to write uses of `caller` very defensively to make sure the expressions are valid for all of the possible resource types and for null values. Managed-resource-tethered actions address a more specific use-case in a way that avoids these problems because `self` is always defined and always of whatever type of resource the action is declared within.

- OpenTofu actions do not support the option of continuing execution when an action fails. As currently proposed, an action failure blocks anything that depends on the action resource instance in the execution graph.

    Again this is motivated mainly by being consistent with how other resource types behave in OpenTofu, although it's also important for the possibility of actions potentially being able to produce results ("computed" attributes) in future.

    If we learn from feedback that the ability to continue on failure is important for similar reasons as for the similar feature of the existing "provisioners" feature then we could potentially introduce an equivalent of that for managed-resource-tethered actions as a new meta-argument inside their `lifecycle` blocks. If we learn of use-cases for this with non-managed-resource-tethered actions then we can decide at that point whether to add that capability at the expense of blocking the introduction of actions having results in future, but doing neither of those things in the initial design leaves our options open for both paths so we can learn more from practical usage before we decide.

Of course, these differences inevitably mean it would not be possible to write a single action resource declaration that both Terraform and OpenTofu would accept. Modules that want to be cross-compatible with Terraform would need to rely on `.tofu` files to declare the actions using OpenTofu's syntax while using `.tf` files of the same names to declare the same actions using Terraform's syntax, and to differentiate how the triggers are declared between the two. That is unfortunate, but the two languages have already drifted in some significant ways anyway, and the design in this proposal has better consistency with the rest of OpenTofu and arguably offers a more general foundation we can generalize to other features rather than actions feeling like they are just "bolted on the side" with a bunch of special-cased integrations.

A related concern is that providers intended for use with Terraform tend to include Terraform-shaped syntax in the examples in the documentation for their action resource types. To avoid confusion we'll need to introduce some extra complexity into the OpenTofu Registry UI's documentation renderer to perform surgical rewrites of those examples into OpenTofu's syntax while preserving the rest of the documentation as-is. The rewriting of the `action` blocks themselves should be possible to implement as a pure-syntax rewrite using `hclwrite`, without requiring access to the provider schema. Rewriting of examples of managed resources triggering actions is likely to be more complicated, because we'd need to locate the corresponding `resource` and `action` blocks and migrate the trigger information from the `resource` block into the `action` block.

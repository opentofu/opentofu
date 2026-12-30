# `prevent_replace` meta-argument

The `prevent_destroy` meta-argument is defined as causing OpenTofu to raise an error whenever a plan calls for deleting an object associated with the resource where it was specified. That argument has long caused confusion because it's only effective when it's present in the configuration at the time when the deletion is planned, but yet a common way to cause that to happen is to remove the `resource` block that declared the object, and that removes the `prevent_destroy` argument at the same time and thus makes it ineffective in practice.

Separately but relatedly, we later extended `prevent_destroy` to accept arbitrary expressions as long as the result is a known boolean value (in [opentofu/opentofu#2522](https://github.com/opentofu/opentofu/issues/2522)) but we were unable to allow this setting to vary between instances of a resource by referring to symbols like `each.value` because the value of that symbol is not defined for an instance that is no longer declared in the configuration. That intentional limitation turned out to be insufficient to prevent problems however, because (as reported in [opentofu/opentofu#4569](https://github.com/opentofu/opentofu/issues/4569)) we allowed these expressions to refer to other values in the containing module instance, and symbols declared in a module instance are defined only when that instance is currently declared in the configuration.

This proposal is the first of two proposals that aim to replace the flawed `prevent_destroy` feature with better-considered language features that together cover the most common desired behavior related to preventing certain important objects from being deleted.

## Preventing "Replacement" instead of "Deletion"

One situation where deletion of objects occurs is during "replace" actions, which are composite actions involving both a create and a delete in either order. Such actions can be proposed in a variety of situations:

1. When a resource instance is identified in the `-replace=ADDR` planning option, which forces this action to be taken instead of a no-op or update action.
2. When a provider reports during the planning phase that a change made in the configuration cannot be handled by an update-in-place, and therefore the only way to converge the desired and actual state is to create a new object with the desired arguments.
3. When a resource configuration includes the `replace_triggered_by` argument referring to another resource instance which has an action in the current plan.
4. When an object was incompletely created on the previous round, and is therefore in the "tainted" state.

We've learned from feedback that a "replace" action is relatively likely to be accidentally chosen as a side-effect of another change due to situations two and three in the previous list, and so many folks use `prevent_destroy` as a way to force that situation to be treated as a planning error.

This proposal describes a feature focused specifically on that situation: rather than making _all_ deletion of objects be treated as an error, it focuses only on trapping these accidental "replace" actions. Because "replace" can only happen for an object that is currently declared in the configuration, this focused feature avoids the challenges with accidentally removing the option at the time when it would be relevant and with using dynamic expressions that refer to `each.value` or to other objects in the same resource instance.

## Detailed Proposal

A `lifecycle` block inside a `resource` block would accept an additional argument called `prevent_replace`, which can be defined using any expression whose result is a known boolean value.

```hcl
variable "instances" {
  type = map(object({
    # ...
    allow_replace = optional(bool, false)
    # ...
  }))
}

resource "aws_instance" "example" {
  for_each = var.instances

  # ...

  lifecycle {
    prevent_replace = !each.value.allow_replace
  }
}
```

In particular, the expression may refer to the `each.key`, `each.value`, and `count.index` symbols with their usual meanings, so that module authors may allow this argument to be set differently for each instance of a resource, as in the example above. If `prevent_replace` is not specified, its default value is `false`.

During the planning phase OpenTofu will evaluate this expression as part of the resource instance object metadata. If the action decided for an object is one of the "replace" actions ("delete then create", "create then delete", or "forget then create") then OpenTofu will test whether `prevent_replace` is set to `true`. If so, the outcome depends on what caused the "replace" action to be planned:

- If replacement was instead caused by an explicit `-replace=ADDR` option or by the previous object being "tainted", OpenTofu raises a warning that applying the plan would replace the object in question but still allows the plan to be applied.

    This behavior is justified for `-replace=ADDR` because that represents explicit operator intent to replace the object, acting as an assertion that they actually meant it.

    It's also justified for a tainted object because that state represents that an object is damaged, either because OpenTofu knows its creation partially failed or because an operator has explicitly marked it as damaged using the `tofu taint` command. The warning message in this case will note that the operator can use the `tofu untaint` command if they've determine that the object is actually functioning well enough to not need replacement.

- If replacement of a previously-valid object was caused implicitly by either the provider's planning response or by the `replace_triggered_by` argument, OpenTofu raises an error and the plan cannot be applied.

    In this case, the error message will include a note that the operator can use `-replace=ADDR` to explicitly override the setting if needed, so that there is still a path to proceed without modifying the configuration if the operator has determined that replacement is justified and has planned some way to deal with it.

If `prevent_replace` has an unknown value when an object is planned for replacement then OpenTofu will produce a similar outcome to had it been set to `true`, but with a different error or warning message that mentions the value being unknown rather than being definitely set, thereby "failing closed" while still allowing the same workarounds if the operator wishes to force replacement anyway. (Refer to [Deferred Actions](#deferred-actions) below for a future consideration on this behavior.)

## Future Considerations

### Stateful deletion protection for resource instance objects

In the discussion about the design flaws of `prevent_destroy` we also identified the need for "stateful deletion protection" for resource instance objects, which would be the companion to this proposal that would complete the process of making the current flawed `prevent_destroy` obsolete.

The design of this is out of scope for this proposal, but the general idea is to track "protected against deletion" as metadata in the state rather than only in the configuration, so that its value can survive the associated resource instance being removed from the configuration. For any object that was previously flagged as protected, deleting it would require either applying a configuration where that setting were disabled _before_ removing the instance from the configuration, or writing a `removed` block that explicitly disables the setting.

The `prevent_replace` option is a complement to stateful deletion protection. Having both is justified because `prevent_replace` handles a more common requirement and allows the greater flexibility of referring to `each.value` because it only involves values from the configuration, whereas deletion protection would require more rigid usage constraints to allow it to be used for objects that are no longer mentioned in the configuration at all. The `prevent_replace` option is also expected to be easier to implement due to essentially being just a refinement of the existing `prevent_destroy` functionality, directly addressing the common need of preventing accidental implicit replacement as opposed to intentional deletion.

### Deferred Actions

This proposal was written at a time when OpenTofu did not yet have support for "deferred actions", which is a potential future workflow enhancement where OpenTofu would be able to handle unknown values in inconvenient places by automatically splitting work over multiple rounds instead of by returning an error.

If deferred actions is implemented in future then `prevent_replace` being unknown when an object is planned for replacement should just cause that action to be deferred in the situations currently proposed to return an error, thereby allowing OpenTofu to re-evaluate the expression in the next round instead of failing conservatively.

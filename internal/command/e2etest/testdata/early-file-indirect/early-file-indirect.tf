variable "child_module_source" {
  type  = string
  const = true
}

module "child" {
  source = var.child_module_source
}

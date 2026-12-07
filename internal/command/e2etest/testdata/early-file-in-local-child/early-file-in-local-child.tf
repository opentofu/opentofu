
variable "child_module_source_filename" {
  type  = string
  const = true
}

module "child" {
  source = "./child"

  child_module_source_filename = var.child_module_source_filename
}

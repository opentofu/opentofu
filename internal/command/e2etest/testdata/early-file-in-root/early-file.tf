
variable "child_module_source_filename" {
  type  = string
  const = true
}

module "test" {
  source = "${file(var.child_module_source_filename)}"
}

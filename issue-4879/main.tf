resource "terraform_data" "example" {
  provisioner "local-exec" {
    when    = destroy
    command = "exit 1"
  }
}

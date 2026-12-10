run "test" {
  module {
    source = "./module"
  }
  assert {
	condition = output.name == "hello"
    error_message = "Incorrect name: ${output.name}"
  }
}

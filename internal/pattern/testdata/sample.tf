variable "size" { type = number }

variable "names" {
  description = "Names."
  type        = list(string)
  default     = []
}

locals {
  one   = join("-", ["a", var.size])
  first = split("/", var.path)[0]
  tags  = merge(var.tags, { env = "prod" }, )
  short = var.size == null ? 1 : var.size
  many  = [1, 2, 3]
  none  = {}
  deep  = data.aws_region.current.name
}

resource "aws_instance" "web" {
  count         = 2
  instance_type = "t3.micro" # Small.
  user_data     = base64encode("x")

  root_block_device {
    encrypted   = false
    volume_size = 10
  }
}

resource "aws_eip" "ip" {}

module "app" {
  source = "./app"
  size   = var.size
}

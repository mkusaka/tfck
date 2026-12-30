variable "settings" {
  type = object({
    delay = optional(number, 30)
    owner = optional(string)
  })
  nullable = false
  default  = {}
}

variable "labels" {
  type = map(string)
}

locals {
  delay = try(var.settings.delay, 60)
  owner = try(var.settings.owner, "unassigned")
  label = try(var.labels["team"], "unknown")
}

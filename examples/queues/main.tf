variable "queues" {
  type = map(object({ delay = number }))
  validation {
    condition     = alltrue([for q in values(var.queues) : q.delay >= 0 && q.delay <= 1200 && floor(q.delay) == q.delay])
    error_message = "invalid"
  }
}
locals {
  queues = { for k, q in var.queues : k => { seconds = q.delay } }
}
resource "aws_sqs_queue" "this" {
  for_each      = local.queues
  name          = each.key
  delay_seconds = each.value.seconds
}

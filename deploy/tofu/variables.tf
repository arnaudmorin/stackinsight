variable "state_passphrase" {
  description = "Passphrase used to encrypt the committed tofu state. Set it with TF_VAR_state_passphrase."
  type        = string
  sensitive   = true

  validation {
    condition     = length(var.state_passphrase) >= 16
    error_message = "The state passphrase must be at least 16 characters long."
  }
}

variable "name" {
  description = "Name prefix for every OpenStack resource."
  type        = string
  default     = "stackinsight"
}

variable "region" {
  description = "OVHcloud Public Cloud region."
  type        = string
  default     = "SBG7"
}

variable "flavor" {
  description = "Instance flavor. b3-8 = 2 vCPU / 8 GB RAM / 50 GB NVMe; b3-16 doubles everything."
  type        = string
  default     = "b3-8"
}

variable "image" {
  description = "Image name. Changes are ignored after creation, so OVH image refreshes do not rebuild the instance."
  type        = string
  default     = "Debian 13"
}

variable "ssh_public_key" {
  description = "Public SSH key installed for the default 'debian' user."
  type        = string
}

variable "admin_cidrs" {
  description = "CIDRs (IPv4 and/or IPv6) allowed to reach SSH."
  type        = list(string)

  validation {
    condition     = length(var.admin_cidrs) > 0 && alltrue([for c in var.admin_cidrs : can(cidrhost(c, 0))])
    error_message = "admin_cidrs must be a non-empty list of valid CIDRs."
  }
}

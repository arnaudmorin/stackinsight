# Copy to terraform.tfvars and commit it: it must hold no secrets.
# The state passphrase goes in TF_VAR_state_passphrase, never here.

ssh_public_key = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC3FttAFuS4JnKpR0WjIHKG9CbXWVUtMHKy+SQ/x0y0+yogn3LATKPqvd8th/W9E37eH6nrLkA2NGwjehEUJ/Dyru+EcFfIgHQSCa8MKCyJFv8Q/zIihqFswNizQVqD5VRuJXJeCM2EFeQYGL82pxQaKO3LrqYRU8RDli1skJUzoMlTiIo3oKeOe0Y4QqmtZ2lU5dytETo9YdVbNgGa6NnZ3jNtxsL3Z+F3RdOj7oYoW3zb6/iPtvbX0x+ZyUXIPg7DZHr5rJL5o5TdtOo6VeXIujOccYNBP8g53vEd5At9Rj4+4TQAnge37F9nhOwCVePBGwnXbp0W/NukIQ1C0zVFRxQq34OujdwD/eRHSbaECQZtcsNj+549bVBRqzZmskuudTxhwOahdUmecsC0g4Vf51Z++A/cKhK+82Fqo46ymoPnzcPUnfhKOipdpLLr5XC7z25LRMhS64gijDW7sqv/lFlSJBJAk/7yrA6kdTqRoF5kqh6lsBw7Y7U7cZCAJLE= arnaud@choupinette"
admin_cidrs    = ["90.59.173.33/32", "109.190.254.0/24"]

region = "SBG7"
flavor = "b3-8"

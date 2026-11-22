output "ipv4" {
  description = "Public IPv4: create the DNS A record with it."
  value       = openstack_compute_instance_v2.this.access_ip_v4
}

output "ipv6" {
  description = "Public IPv6: create the DNS AAAA record with it."
  value       = trim(openstack_compute_instance_v2.this.access_ip_v6, "[]")
}

output "ssh" {
  value = "ssh debian@${openstack_compute_instance_v2.this.access_ip_v4}"
}

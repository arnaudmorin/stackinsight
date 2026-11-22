locals {
  admin_v4 = [for c in var.admin_cidrs : c if !strcontains(c, ":")]
  admin_v6 = [for c in var.admin_cidrs : c if strcontains(c, ":")]
}

resource "openstack_compute_keypair_v2" "admin" {
  name       = "${var.name}-admin"
  public_key = var.ssh_public_key
}

resource "openstack_networking_secgroup_v2" "this" {
  name        = var.name
  description = "stackinsight: SSH from admins, HTTP/HTTPS from anywhere"
}

resource "openstack_networking_secgroup_rule_v2" "web" {
  for_each = {
    for pair in setproduct([80, 443], ["IPv4", "IPv6"]) :
    "${pair[0]}-${pair[1]}" => { port = pair[0], ethertype = pair[1] }
  }

  security_group_id = openstack_networking_secgroup_v2.this.id
  direction         = "ingress"
  ethertype         = each.value.ethertype
  protocol          = "tcp"
  port_range_min    = each.value.port
  port_range_max    = each.value.port
  remote_ip_prefix  = each.value.ethertype == "IPv4" ? "0.0.0.0/0" : "::/0"
}

resource "openstack_networking_secgroup_rule_v2" "ssh" {
  for_each = merge(
    { for c in local.admin_v4 : c => "IPv4" },
    { for c in local.admin_v6 : c => "IPv6" },
  )

  security_group_id = openstack_networking_secgroup_v2.this.id
  direction         = "ingress"
  ethertype         = each.value
  protocol          = "tcp"
  port_range_min    = 22
  port_range_max    = 22
  remote_ip_prefix  = each.key
}

resource "openstack_networking_secgroup_rule_v2" "icmp" {
  for_each = { IPv4 = "icmp", IPv6 = "ipv6-icmp" }

  security_group_id = openstack_networking_secgroup_v2.this.id
  direction         = "ingress"
  ethertype         = each.key
  protocol          = each.value
}

# All data (the SQLite database in /srv/stackinsight) lives on the
# instance's local disk: it can be rebuilt from Gerrit at any time.
resource "openstack_compute_instance_v2" "this" {
  name            = var.name
  flavor_name     = var.flavor
  image_name      = var.image
  key_pair        = openstack_compute_keypair_v2.admin.name
  security_groups = [openstack_networking_secgroup_v2.this.name]
  user_data       = file("${path.module}/cloud-init.yaml")

  network {
    name = "Ext-Net"
  }

  lifecycle {
    ignore_changes = [image_name, image_id, user_data]
  }
}

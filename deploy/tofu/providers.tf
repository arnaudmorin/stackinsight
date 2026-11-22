# Credentials come from the OVHcloud openrc file (OS_AUTH_URL, OS_USERNAME,
# OS_PASSWORD, OS_PROJECT_ID, ...). Never commit that file.
provider "openstack" {
  region = var.region
}

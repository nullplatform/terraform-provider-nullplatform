# Configure an installed package for a place: production, in one namespace of
# the account the package is installed at.
resource "nullplatform_package_configuration" "flags_production" {
  package_id = nullplatform_package_installation.flags.package_id
  nrn        = "organization=123:account=456:namespace=789"
  dimensions = { environment = "production" }

  # Configure the place again when the installation moves to another version.
  version = nullplatform_package_installation.flags.default_version

  # The package's values at the place, by the names its manifest reads.
  values = jsonencode({
    settings = { default_size = "large" }
    channel  = { selector = { cluster = "production" } }
  })
}

# What the package's own tasks answered while configuring the place.
output "flags_production_outputs" {
  value = nullplatform_package_configuration.flags_production.outputs
}

# A place with no dimensions is everything under the NRN. With no_hooks no
# task of the package runs, so the machine needs neither git nor mise.
resource "nullplatform_package_configuration" "flags_everywhere" {
  package_id = nullplatform_package_installation.flags.package_id
  nrn        = "organization=123:account=456"
  no_hooks   = true
}

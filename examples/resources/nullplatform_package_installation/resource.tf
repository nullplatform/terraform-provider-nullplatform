# Find a package published for every organization, then install it in one
# account. New services there are born with the revision installed here.
data "nullplatform_package" "lambda" {
  visible_at = "organization=123:account=456"
  slug       = "scopes-lambda"
}

resource "nullplatform_package_installation" "lambda" {
  nrn                 = "organization=123:account=456"
  package_id          = data.nullplatform_package.lambda.id
  default_revision_id = data.nullplatform_package.lambda.revision_id

  # Optional: where inside the organization the specification is usable.
  # Defaults to [nrn].
  visible_to = ["organization=123:account=456:namespace=789"]
}

# A package published with `np package publish` keeps its manifest, and
# installing it runs it: the platform creates what the manifest says for
# install, and the tasks of its hooks run on the machine that runs Terraform
# (which needs git and mise, or no_hooks). What was made is read back.
data "nullplatform_package" "flags" {
  nrn     = "organization=123:account=456"
  slug    = "feature-flags"
  version = "0.2.0"
}

resource "nullplatform_package_installation" "flags" {
  nrn                 = "organization=123:account=456"
  package_id          = data.nullplatform_package.flags.id
  default_revision_id = data.nullplatform_package.flags.revision_id

  # Optional: the package's own parameters where it is installed.
  meta = jsonencode({ time_zone = "UTC" })
}

output "flags_installed" {
  value = nullplatform_package_installation.flags.resources
}

#!/usr/bin/env bash
# Regenerates the registry docs (docs/index.md, docs/resources,
# docs/data-sources) from the provider's schema, templates/ and examples/.
# Run it after changing a schema, a description or an example, and commit the
# result. docs/repo is not touched. Needs tofu; contacts no switch.
set -euo pipefail
cd "$(dirname "$0")"

tfplugindocs=github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@v0.25.0
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

go build -o "$work/bin/terraform-provider-fs3900" .
printf 'provider_installation {\n  dev_overrides { "0xNF/fs3900" = "%s" }\n  direct {}\n}\n' "$work/bin" > "$work/dev.tfrc"
printf 'terraform {\n  required_providers {\n    fs3900 = { source = "0xNF/fs3900" }\n  }\n}\n' > "$work/main.tf"

# tfplugindocs only looks the provider up under a hashicorp/ address.
TF_CLI_CONFIG_FILE="$work/dev.tfrc" tofu -chdir="$work" providers schema -json |
  sed 's|"registry.opentofu.org/0xnf/fs3900"|"registry.terraform.io/hashicorp/fs3900"|' > "$work/schema.json"

tofu fmt -recursive examples/resources examples/data-sources examples/provider
go run "$tfplugindocs" generate --provider-name fs3900 --providers-schema "$work/schema.json"

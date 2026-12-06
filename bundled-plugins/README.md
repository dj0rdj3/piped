# Official plugins

These project-maintained plugins are distributed as separate packages and use the same public SDK, WASI sandbox, archive format, capability
grants, and exact SHA-256 approvals as third-party plugins. Nothing here is
installed, embedded in the Piped binary, approved, or enabled automatically.

For developers, `make plugins` builds one `bin/plugins/piped-plugins.tar.gz` release bundle, containing all plugin packages, `SHA256SUMS`, and `APPROVALS`.

Start with [Proxmox](proxmox/README.md). The platform contract is in
[docs/PLUGINS.md](../docs/PLUGINS.md). Copy an example into a separate project to
build your own plugin; its backend must depend only on the public SDK and standard
WASI facilities, never Piped's internal packages.

For a separate Go module, point the public SDK dependency at a reviewed Piped
checkout with `go mod edit -require=piped@v0.0.0 -replace=piped=/path/to/piped`.
The plugin source does not import `piped/internal` packages.

Read the [official plugin guides](https://dj0rdj3.github.io/piped/docs/official-plugins/) for installation and usage.

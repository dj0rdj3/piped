# Security policy

Piped runs scripts supplied by administrators on trusted homelab hosts. Every application account is
an administrator. Run it on a private network behind an HTTPS reverse proxy, keep its backend
listener private, and give personal API keys only the scopes they need.

Report suspected vulnerabilities through
[GitHub private vulnerability reporting](https://github.com/dj0rdj3/piped/security/advisories/new).
Include the affected version, deployment method, impact, and a minimal reproduction using synthetic
data. Do not include deployment keys, passwords, API tokens, private SSH keys, backups, or access to
real hosts. If the private reporting form is unavailable, open an issue requesting a private contact
channel without disclosing the vulnerability. Do not test installations or infrastructure you do not
own.

Before 1.0, security fixes target the latest published beta. After 1.0, fixes target the latest
patch of the current stable minor release; upgrading may be required. Older releases and modified
builds have no maintenance promise. We cannot promise a response or fix by a particular deadline.
Please coordinate confirmed issues privately until a correction and an appropriate advisory are
available.

Before stopping Piped, the updater verifies Sigstore proof from the official release workflow,
checks downloaded file hashes, and pins container images to immutable identities. If verification
fails, your running installation stays unchanged. These checks establish where a release came from;
signed code can still contain defects, and a compromised operator account or host remains a risk.

Releases include an SPDX dependency inventory covering compiled Go modules, the Go toolchain and
standard library, locked npm dependencies, container CA/timezone data package versions, and artifact
hashes. Build dependencies are identified separately and unknown licenses are marked explicitly.
Runtime data records identify their source packages; the scratch image only includes the required
files. The inventory is not a license audit. Release checks also require fresh dependency and artifact
vulnerability scans.

Docker build images and the Dockerfile frontend are pinned by digest. Update the version and digest
together after reviewing upstream changes and rerunning the release checks. CA roots and timezone
packages are refreshed during builds and their actual versions are recorded; these packages remain
deliberately updateable as certificates and time rules change.

Plugin connections verify HTTPS certificates by default. Explicit connection exceptions and
operator-provided CA roots remain available for homelab services; these settings never change
release-signature checks or update trust. SSH host-key approval, browser origin checks, operation
scopes, encrypted storage, and the plugin sandbox each provide separate protections.

See [compatibility](docs/COMPATIBILITY.md), [operations](docs/OPERATIONS.md), and the
[effective requirements](REQUIREMENTS.md) for supported behavior and recovery.

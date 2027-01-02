# Contributing

Thank you for helping with ProtonSync. Please keep personal data, live
credentials and mailbox contents out of issues, pull requests and test
fixtures.

## Development setup

ProtonSync’s native suite builds on Ubuntu 24.04 or a compatible Linux
host, x86-64 or ARM64.

Install:

- Blood 0.0.27
- Go 1.25 or newer with cgo
- `build-essential`, `libssl-dev`, `openssl`, `sqlite3`, `clang-18`,
  `libclang-rt-18-dev`
- Node.js 20+ and npm for the browser bundle
- `jq`, GnuPG and standard shell tools

From the repository root, as a regular user:

```sh
./install.sh --build
```

Blood packages live under `blood/`, `dav-blood/` and `proton/`. After
editing Blood sources, run `blood check` and `blood test` in the package
you changed.

## Tests

Never run installation, upgrade or remote tests on a host that contains
real accounts. Use synthetic fixtures only.

Useful checks:

```sh
git ls-files -z | native/check-sources.sh
native/export-source.sh
native/remote-config-test.sh
tests/build_native.sh
tests/check_auth.sh
```

The [CI workflow](.github/workflows/blood.yml) builds a source archive,
runs the native Linux checks and exercises a disposable install. Match
that workflow when you can.

Do not point tests at a live Proton account. Do not commit `.env` files,
session stores, `remote.yaml`, device credentials or mail exports.

## Pull requests

1. Branch from `main`.
2. Keep the change focused. Update docs when behavior, setup or security
   guidance changes.
3. Use reserved example names such as `example.com` and
   `user@example.com`.
4. Run the relevant tests and fix failures you introduced.
5. Describe what changed, how you tested it, and any remaining limits.

By contributing, you agree that your changes are licensed under the same
terms as the files you edit. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

## Security issues

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

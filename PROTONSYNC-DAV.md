# ProtonSync on a small VPS

Use the [native family server guide](dav-blood/README.md#standalone-family-server)
and [example TOML](dav-blood/deploy/example.toml). Complete enrollment
before switching the proxy. Keep the existing deployment available for rollback.

For an existing ProtonSync 0.2.0 deployment, the [archived operating guide](https://github.com/jpthor/protonsync/blob/241f1c5/PROTONSYNC-DAV.md)
and [deployment files](https://github.com/jpthor/protonsync/tree/241f1c5/deploy/protonsync-dav)
remain available.

## Capacity and monitoring

See the [native DAV guide](dav-blood/README.md) for request limits and
diagnostics. A matching native MCP owner can also serve DAV for the same
account. Include each additional account's owner in the host memory budget.

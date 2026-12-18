<div align="center">
  <h1>tap-sdk</h1>

  <p>
    <strong>Build Taproot Assets applications</strong>
  </p>

  <p>
    <a href="https://pkg.go.dev/github.com/lightninglabs/tap-sdk"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/lightninglabs/tap-sdk.svg"/></a>
    <a href="https://github.com/lightninglabs/tap-sdk/actions"><img alt="CI" src="https://github.com/lightninglabs/tap-sdk/actions/workflows/main.yml/badge.svg"/></a>
    <a href="LICENSE"><img alt="MIT Licensed" src="https://img.shields.io/badge/license-MIT-blue.svg"/></a>
    <a href="go.mod"><img alt="Go 1.27.5+" src="https://img.shields.io/badge/go-1.27.5%2B-lightgrey.svg"/></a>
  </p>
</div>

`tap-sdk` is the application SDK for
[Taproot Assets](https://github.com/lightninglabs/taproot-assets). It wraps a
running `tapd` node with a typed, developer-facing API for issuing, receiving,
sending, proving, burning, and discovering assets.

The SDK intentionally does not mirror tapd one-to-one. It exposes the asset
model developers usually want:

- `AssetRef` as the stable handle for assets across wallet, issuer, proof,
  burn, balance, event, and universe flows.
- `Asset`, `Collection`, and `Issuance` as distinct business concepts.
- High-level `Wallet`, `Issuer`, and `Universe` surfaces for common workflows.
- Direct `grpc` and `rest` transport packages for connection setup and advanced RPC-shaped access.

The Go package is the first implementation. The API model is designed to be
portable to TypeScript, Rust, Python, Kotlin, and Swift bindings over time.

## Install

```bash
go get github.com/lightninglabs/tap-sdk@v0.4.0
```

Add the module replacements required by the LND and tapd dependencies to
your application module (Go does not inherit dependency replacements):

```bash
go mod edit -replace=google.golang.org/protobuf=github.com/lightninglabs/protobuf-go-hex-display@v1.36.11-hex-display
go mod edit -replace=github.com/golang-migrate/migrate/v4=github.com/lightninglabs/migrate/v4@v4.18.2-9023d66a-fork-pr-2.0.20251211093704-71c1eef09789
go mod tidy
```

## Compatibility

| tap-sdk | tapd / Taproot Assets | lnd | Go |
|---------|------------------------|-----|----|
| `v0.4.x`, `main` | v0.9.0 or newer | v0.22.0-beta | 1.27.5+ |
| `v0.3.x` | v0.8.5 or newer | v0.21.4-beta | 1.27.3+ |
| `v0.2.x` | v0.8.3 | v0.21.3-beta | 1.26.0+ |
| `v0.1.x` | v0.8.0 or newer | v0.21.0-beta or newer | 1.25.10+ |

The v0.4.x line requires `tapd` v0.9.0 or newer paired with `lnd` v0.22.0-beta
(not v0.21.x). See [Compatibility](docs/compatibility.md) for upgrade details.

The SDK remains pre-v1; public APIs may change between minor releases.

## Quick Start

```go
package main

import (
	"context"
	"log"

	tapsdk "github.com/lightninglabs/tap-sdk"
	tapgrpc "github.com/lightninglabs/tap-sdk/grpc"
)

func main() {
	ctx := context.Background()

	client, err := tapgrpc.NewClient(&tapgrpc.Config{
		Host:     "localhost:10029",
		Network:  tapsdk.NetworkRegtest,
		TLS:      tapgrpc.TLSFromPath("/path/to/tls.cert"),
		Macaroon: tapsdk.MacaroonFromPath("/path/to/admin.macaroon"),
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	wallet := tapsdk.NewWallet(client, tapsdk.NetworkRegtest)
	issuer := wallet.NewIssuer()

	token, err := issuer.CreateFungible(ctx, tapsdk.FungibleAssetSpec{
		Name:   "example-token",
		Amount: 1_000_000,
	})
	if err != nil {
		log.Fatal(err)
	}

	balance, err := wallet.GetBalance(ctx, token.AssetRef)
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("asset=%s balance=%d", token.AssetRef, balance)
}
```

## Packages

| Package | Role |
|---------|------|
| `github.com/lightninglabs/tap-sdk` | Public asset model, `Wallet`, `Issuer`, `Universe`, builders, errors, and all business types |
| `github.com/lightninglabs/tap-sdk/grpc` | gRPC transport, TLS config, macaroon auth, tapd marshal/unmarshal |
| `github.com/lightninglabs/tap-sdk/rest` | REST transport, TLS config, macaroon auth, WebSocket event streams |
| `github.com/lightninglabs/tap-sdk/embedded` | In-process transport: holds, verifies and moves assets inside the host application, with no tapd |
| `github.com/lightninglabs/tap-sdk/macaroon` | Low-level macaroon source helpers |

Most application code imports the root package plus one transport package.
Advanced integrations can use `wallet.Client()` to reach low-level methods
without importing `taprpc`.

Low-level `ListAssetRecords` results include an optional `AnchorOutpoint` for
each concrete wallet output. Pass this outpoint to `Wallet.ExportProofFile`
when a script key has been reused, so the archive selects the exact output's
proof. Records without chain anchor information leave the field nil. Both
transports reject noncanonical anchor outpoint strings.

## What You Can Build Today

- Wallet apps that issue, receive, send, burn, and list Taproot Assets.
- Services that mint fungibles, standalone NFTs, and NFT collections.
- Indexing and discovery tools backed by universe roots and proofs.
- Proof import/export flows for out-of-band delivery.
- Ownership proof flows for proving wallet control of assets.
- Regtest-backed test suites that exercise both gRPC and REST transports.

Lightning-native Taproot Assets flows such as RFQ, price oracles, asset
channels, and Portfolio Pilot are intentionally outside the current SDK
surface.

## Demos

- [Remote Signing Coordinator](demos/remote-signing-coordinator/README.md) -
  runnable regtest demo for reviewing and signing external Issuance requests
  through a Go coordinator and Next.js dashboard.

## Documentation

- [Getting Started](docs/getting-started.md)
- [Asset Model](docs/asset-model.md)
- [Transports and Auth](docs/transports.md)
- [Compatibility](docs/compatibility.md)
- [Architecture](docs/architecture.md)
- [Design Decisions](docs/design/README.md)
- [Integration Tests](itest/README.md)
- [Contributing](CONTRIBUTING.md)

## License

Licensed under the [MIT License](LICENSE).

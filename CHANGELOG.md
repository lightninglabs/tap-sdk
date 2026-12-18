# Changelog

`tap-sdk` is pre-v1. Until `v1.0.0`, public APIs may change while the SDK
settles around Taproot Assets v0.8 and the planned multi-language model.

## [Unreleased]

### Added

- `embedded.Config.SplitTreeActivationHeight` to configure the block height
  from which split commitment trees must use `BranchV1` branches (defaulting to
  the network height).
- `AssetLeafKey.AssetID` and `UniverseInfo.TreeVersion` for universe tree
  version 1 support across gRPC, REST, and the embedded courier.

### Changed

- Align `main` with `taproot-assets` v0.9 (`BranchV1` split commitment trees
  and universe tree version 1), targeting `tapd` v0.9.0 paired with `lnd`
  v0.22.0-beta (not `lnd` v0.21.x).
- Bump Go to 1.27.5 and update `taproot-assets` and `taprpc` to `main`
  (`dd8479bc`).
- Require `BranchV1` split commitment trees on unconfirmed custom-anchor
  `ProofPath` transitions while preserving historical confirmed co-input bases.
- Return `codes.InvalidArgument` from embedded `PublishAndLogTransfer` when
  anchor transaction fee calculation rejects an invalid PSBT.
- Bump the pinned regtest `tapd` image to v0.8.9 with
  `splittreeactivationheight=1` enabled until `tapd` v0.9.0 and `lnd`
  v0.22.0-beta are released.

## [0.3.0] - 2026-10-07

### Changed

- Require tapd v0.8.5 or newer. New commitments always use V1 transition
  proofs; valid historical confirmed proof histories remain spendable.
- Include spender leaves in commitment previews and commit verification.
- Require split-root, spender, and root-locator evidence in new custom-anchor
  packages and unconfirmed proof paths.
- Integration tests use tapd v0.8.5 and lnd v0.21.4-beta, with proof rules
  activated from regtest height 1 on both nodes.

### Removed

- The public `TransitionProofVersion` type and constants, and the
  `CommitVirtualPsbtsRequest.TransitionProofVersion` selector. Callers must
  remove the selector when upgrading; V0 proof construction is no longer
  supported.

## [0.2.0] - 2026-09-08

### Added

- Custom-anchor planning, preview, commit, external signing, and publication
  with explicit caller-funded transaction constraints.
- Compressed-key MuSig2 signing plans and timeout script-path spends.
- Compact proof paths with recursive co-input verification and confirmation.
- Output asset commitments exposed through SDK-owned types.

### Changed

- Public Bitcoin types use btcd v2 modules and require Go 1.26.0 or newer.
- Integration tests use tapd v0.8.3 and lnd v0.21.3-beta.

## [0.1.0] - 2026-06-08

Initial public Go SDK release for building Taproot Assets applications against
tapd v0.8.0 or newer.

### Added

- Typed `Wallet`, `Issuer`, and `Universe` surfaces over tapd.
- SDK-owned asset, collection, issuance, proof, burn, balance, transfer, and
  event types.
- gRPC and REST transports with TLS and macaroon authentication helpers.
- Address-based sends, low-level virtual PSBT builders, minting, proofs,
  universe sync, burns, ownership proofs, and event subscriptions.
- Regtest integration suite and remote-signing coordinator demo.

### Changed

- Taproot Assets / tapd v0.8.0 or newer.
- lnd v0.21.0-beta or newer for SDK validation.
- Go 1.25.10 or newer.

`v0.1.0` is intentionally pre-v1 because the SDK is still missing some planned
workflows and has not yet been broadly tested by external developers.

[Unreleased]: https://github.com/lightninglabs/tap-sdk/compare/v0.3.0...HEAD
[0.3.0]: https://github.com/lightninglabs/tap-sdk/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/lightninglabs/tap-sdk/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/lightninglabs/tap-sdk/releases/tag/v0.1.0

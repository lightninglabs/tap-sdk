# Changelog

`tap-sdk` is pre-v1. Until `v1.0.0`, public APIs may change while the SDK
settles around Taproot Assets v0.9 and the planned multi-language model.

## [Unreleased]

## [0.4.0] - 2026-12-18

### Added

- Embedded in-process engine (`embedded` package, including `js/wasm` support)
  with pluggable store, key ring, signer, chain, address, and gRPC proof
  courier (`embedded/courier`) ports: supports V2 address creation, receive
  tracking through chain re-orgs, `SendAsset` via a host wallet, composed V2
  addresses, `SIGHASH_NONE` signing, and `InputProofFiles` on publish.
- `embedded.Config.ProofActivationHeight` and
  `embedded.Config.SplitTreeActivationHeight` to configure the proof and
  `BranchV1` split-tree activation heights (defaulting to each network's
  height).
- `customanchor` package extracted from the root package, with backend-signed
  anchor input plans (`PublishAndLogTransferRequest.SignAnchorInputs`),
  caller-supplied `InputProofFiles` on publish, V2 address outputs,
  `SIGHASH_NONE` isolated inputs, shared-outpoint co-inputs, and multi-leaf
  anchor inventory verification.
- Caller-funded anchors and passive PSBT signing on `TxBuilder`, and
  `AssetVersion` selection on interactive transfer outputs.
- `grpc.NewClientFromConn` for reusing an existing gRPC connection.
- `AssetLeafKey.AssetID` and `UniverseInfo.TreeVersion` for universe tree
  version 1 support across gRPC, REST, and the embedded courier.
- `DecimalDisplay`, `BlockTime`, anchor outpoints, and transfer-output
  ownership flags on SDK asset/transfer records.

### Changed

- Require `tapd` v0.9.0 or newer paired with `lnd` v0.22.0-beta (not
  `lnd` v0.21.x), and require Go 1.27.5 or newer.
- Update dependencies to `taproot-assets` v0.9.0, `taprpc` v1.4.0,
  `lnd` v0.22.0-beta, `btcd` v0.28.0, and `protobuf-go-hex-display`
  v1.36.11-hex-display.
- Emit and require `BranchV1` split commitment trees on new splits and
  unconfirmed custom-anchor `ProofPath` transitions while preserving
  historical confirmed co-input bases.
- Send `tree_version=1` on universe `AssetLeafKeys` requests across gRPC and
  REST.
- Return `codes.InvalidArgument` from embedded `PublishAndLogTransfer` when
  anchor transaction fee calculation rejects an invalid PSBT.
- Integration tests use `tapd` v0.9.0 and `lnd` v0.22.0-beta, with both
  `proofactivationheight=1` and `splittreeactivationheight=1` enabled.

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

[Unreleased]: https://github.com/lightninglabs/tap-sdk/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/lightninglabs/tap-sdk/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/lightninglabs/tap-sdk/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/lightninglabs/tap-sdk/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/lightninglabs/tap-sdk/releases/tag/v0.1.0

package customanchor

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	tapsdk "github.com/lightninglabs/tap-sdk"
	"github.com/lightninglabs/taproot-assets/asset"
	"github.com/lightninglabs/taproot-assets/proof"
	"github.com/stretchr/testify/require"
)

// TestEncodeTapscriptSibling verifies sibling preimage encoding for 1-leaf and
// 2-leaf tapscript plans, plus empty and invalid plans.
func TestEncodeTapscriptSibling(t *testing.T) {
	t.Parallel()

	encoded, err := EncodeTapscriptSibling(TapscriptPlan{})
	require.NoError(t, err)
	require.Nil(t, encoded)

	oneLeaf, err := EncodeTapscriptSibling(TapscriptPlan{
		TapLeaves: []tapsdk.TapLeaf{{Script: []byte{0x51}}},
	})
	require.NoError(t, err)
	require.NotEmpty(t, oneLeaf)

	twoLeaves, err := EncodeTapscriptSibling(TapscriptPlan{
		TapLeaves: []tapsdk.TapLeaf{
			{Script: []byte{0x51}},
			{Script: []byte{0x52}},
		},
	})
	require.NoError(t, err)
	require.NotEmpty(t, twoLeaves)

	// Re-encoding already-serialized bytes round-trips identically.
	roundTrip, err := EncodeTapscriptSibling(TapscriptPlan{
		SerializedSibling: twoLeaves,
	})
	require.NoError(t, err)
	require.Equal(t, twoLeaves, roundTrip)

	// Both leaves and serialized bytes are rejected.
	_, err = EncodeTapscriptSibling(TapscriptPlan{
		TapLeaves:         []tapsdk.TapLeaf{{Script: []byte{0x51}}},
		SerializedSibling: twoLeaves,
	})
	require.Error(t, err)
}

// TestSingleInputWitnessAndV2AddressValidation checks Request validation for
// AssetWitnessPlan.SingleInput and AssetScriptV2Address outputs.
func TestSingleInputWitnessAndV2AddressValidation(t *testing.T) {
	t.Parallel()

	// SingleInput requires AssetWitnessCallerProvided.
	err := (&AssetWitnessPlan{
		Mode:        AssetWitnessBackendSigner,
		SingleInput: true,
	}).Validate()
	require.ErrorContains(t, err, "single-input isolation")

	err = (&AssetWitnessPlan{
		Mode:        AssetWitnessCallerProvided,
		Stack:       [][]byte{{0x01}},
		SingleInput: true,
	}).Validate()
	require.NoError(t, err)

	// AssetScriptV2Address requires a non-empty address and allows empty
	// Anchor metadata (inherited from the decoded address).
	assetRef := tapsdk.AssetRefFromAssetID(tapsdk.AssetID{0xaa})
	err = (&AssetOutput{
		ID:             "v2-out",
		AssetRef:       assetRef,
		Amount:         100,
		AnchorValueSat: 330,
		Script: AssetScriptPlan{
			Mode:      AssetScriptV2Address,
			V2Address: &AssetV2AddressScriptPlan{},
		},
	}).Validate()
	require.ErrorContains(t, err, "V2 address is required")

	err = (&AssetOutput{
		ID:             "v2-out",
		AssetRef:       assetRef,
		Amount:         100,
		AnchorValueSat: 330,
		Script: AssetScriptPlan{
			Mode: AssetScriptV2Address,
			V2Address: &AssetV2AddressScriptPlan{
				Address: "taprt1dummy",
			},
		},
	}).Validate()
	require.NoError(t, err)

	// VerifySingleInputSigHashNoneWitness rejects malformed witness shapes.
	err = VerifySingleInputSigHashNoneWitness(nil, nil)
	require.ErrorContains(t, err, "1 stack item")

	err = VerifySingleInputSigHashNoneWitness(nil, [][]byte{make([]byte, 64)})
	require.ErrorContains(t, err, "65 bytes")

	badType := make([]byte, 65)
	badType[64] = 0x01 // SIGHASH_ALL
	err = VerifySingleInputSigHashNoneWitness(nil, [][]byte{badType})
	require.ErrorContains(t, err, "SIGHASH_NONE")
}

// TestSingleInputSigHashNoneGoldenVector pins the canonical 1-input virtual
// transaction and SIGHASH_NONE signature digest for a fixed V1 asset tip so
// cross-party signer/verifier compatibility cannot drift silently.
func TestSingleInputSigHashNoneGoldenVector(t *testing.T) {
	t.Parallel()

	privBytes, err := hex.DecodeString(
		"0102030405060708090a0b0c0d0e0f10" +
			"1112131415161718191a1b1c1d1e1f20",
	)
	require.NoError(t, err)
	_, scriptPub := btcec.PrivKeyFromBytes(privBytes)

	var genesisHash chainhash.Hash
	copy(genesisHash[:], bytes.Repeat([]byte{0x11}, chainhash.HashSize))

	anchorTx := wire.NewMsgTx(2)
	anchorTx.AddTxIn(wire.NewTxIn(&wire.OutPoint{
		Hash:  genesisHash,
		Index: 0,
	}, nil, nil))
	anchorTx.AddTxOut(wire.NewTxOut(1_000, bytes.Repeat([]byte{0x51}, 34)))

	tip := &proof.Proof{
		AnchorTx: *anchorTx,
		Asset: asset.Asset{
			Version: asset.V1,
			Genesis: asset.Genesis{
				FirstPrevOut: wire.OutPoint{
					Hash:  genesisHash,
					Index: 0,
				},
				Tag:         "golden-usdt",
				OutputIndex: 0,
				Type:        asset.Normal,
			},
			Amount: 1_000,
			ScriptKey: asset.ScriptKey{
				PubKey: scriptPub,
			},
		},
	}

	vTx, prevOut, gotKey, err := singleInputSigHashNoneVirtualTxFromTip(tip)
	require.NoError(t, err)
	require.True(t, scriptPub.IsEqual(gotKey))
	require.Len(t, vTx.TxIn, 1)
	require.Equal(t, int64(1_000), prevOut.Value)

	prevOutFetcher := txscript.NewCannedPrevOutputFetcher(
		prevOut.PkScript, prevOut.Value,
	)
	sigHashes := txscript.NewTxSigHashes(vTx, prevOutFetcher)
	sigHash, err := txscript.CalcTaprootSignatureHash(
		sigHashes, txscript.SigHashNone, vTx, 0, prevOutFetcher,
	)
	require.NoError(t, err)

	// Re-computing on the same tip must be deterministic and match the
	// pinned cross-party digest.
	vTx2, prevOut2, _, err := singleInputSigHashNoneVirtualTxFromTip(tip)
	require.NoError(t, err)
	require.Equal(t, vTx.TxIn[0].PreviousOutPoint,
		vTx2.TxIn[0].PreviousOutPoint)
	require.Equal(t, prevOut.PkScript, prevOut2.PkScript)

	const wantSigHash = "bc55412ab1dfd4872f816d26e23ace104cba69aeb4e12272f" +
		"0c528e5ab2042d4"
	require.Equal(t, wantSigHash, hex.EncodeToString(sigHash))
}

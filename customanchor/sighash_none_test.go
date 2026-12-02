package customanchor

import (
	"testing"

	tapsdk "github.com/lightninglabs/tap-sdk"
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

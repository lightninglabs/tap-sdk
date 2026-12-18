package customanchor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	tapsdk "github.com/lightninglabs/tap-sdk"
	"github.com/lightninglabs/taproot-assets/address"
	"github.com/lightninglabs/taproot-assets/asset"
	"github.com/lightninglabs/taproot-assets/commitment"
	"github.com/lightninglabs/taproot-assets/mssmt"
	"github.com/lightninglabs/taproot-assets/proof"
	"github.com/lightninglabs/taproot-assets/tappsbt"
	"github.com/lightninglabs/taproot-assets/tapscript"
	"github.com/lightninglabs/taproot-assets/tapsend"
	"github.com/lightninglabs/taproot-assets/vm"
	"github.com/lightningnetwork/lnd/keychain"
	"github.com/stretchr/testify/require"
)

// TestAssetProofPathRequiresActivationEvidence rejects incomplete new
// transitions even when a caller supplies a pre-activation confirmed base.
func TestAssetProofPathRequiresActivationEvidence(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	split := newAssetProofPathSplitTransition(
		t, fixture.baseProof, testPrivateKey(t, 1),
	)
	tests := []struct {
		name       string
		transition *proof.Proof
		mutate     func(*proof.Proof)
		wantErr    error
	}{
		{
			name:       "spender proofs",
			transition: fixture.transition,
			mutate: func(p *proof.Proof) {
				p.InclusionProof.CommitmentProof.
					SpenderProofs = nil
			},
			wantErr: proof.ErrMissingSpenderProofs,
		},
		{
			name:       "root locator",
			transition: split,
			mutate: func(p *proof.Proof) {
				p.RootLocatorProof = nil
			},
			wantErr: proof.ErrMissingRootLocatorProof,
		},
		{
			name:       "split root STXOs",
			transition: split,
			mutate: func(p *proof.Proof) {
				p.SplitRootProof.CommitmentProof.
					STXOProofs = nil
			},
			wantErr: proof.ErrMissingSplitSTXOProofs,
		},
		{
			name:       "split root spenders",
			transition: split,
			mutate: func(p *proof.Proof) {
				p.SplitRootProof.CommitmentProof.
					SpenderProofs = nil
			},
			wantErr: proof.ErrMissingSpenderProofs,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw, err := test.transition.Bytes()
			require.NoError(t, err)
			transition, err := proof.Decode(raw)
			require.NoError(t, err)
			test.mutate(transition)
			raw, err = transition.Bytes()
			require.NoError(t, err)
			path := &ProofPath{
				ConfirmedBaseProof: fixture.baseProofFile,
				Steps: []ProofPathStep{{
					TransitionProof: raw,
				}},
			}
			err = path.Validate()
			require.ErrorIs(t, err, ErrProofPathInvalid)
			require.ErrorIs(t, err, test.wantErr)
		})
	}
}

// TestAssetProofPathVerifiesSpenders rejects a present but invalid spender
// inclusion proof using the native proof verifier.
func TestAssetProofPathVerifiesSpenders(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	commitmentProof := fixture.transition.InclusionProof.CommitmentProof
	for key := range commitmentProof.SpenderProofs {
		for _, stxoProof := range commitmentProof.STXOProofs {
			commitmentProof.SpenderProofs[key] = stxoProof
		}
	}
	transition, err := fixture.transition.Bytes()
	require.NoError(t, err)
	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: transition,
		}},
	}
	require.NoError(t, path.Validate())
	_, err = path.Verify(context.Background(), &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	})
	require.ErrorIs(t, err, commitment.ErrInvalidTaprootProof)
}

// TestAssetProofPathSpendsHistoricalV0Base keeps activation policy for the
// confirmed history with the confirmed verifier, while checking each new step.
func TestAssetProofPathSpendsHistoricalV0Base(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	legacy := fixture.transition
	legacy.Version = proof.TransitionV0
	legacy.InclusionProof.CommitmentProof.SpenderProofs = nil
	base, err := proof.NewFile(proof.V0, *fixture.baseProof, *legacy)
	require.NoError(t, err)
	var encodedBase bytes.Buffer
	require.NoError(t, base.Encode(&encodedBase))

	transition := newAssetProofPathTransition(
		t, legacy, testPrivateKey(t, 3), testPrivateKey(t, 4),
	)
	raw, err := transition.Bytes()
	require.NoError(t, err)
	path := &ProofPath{
		ConfirmedBaseProof: encodedBase.Bytes(),
		Steps: []ProofPathStep{{
			TransitionProof: raw,
		}},
	}
	_, err = path.Verify(context.Background(), &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	})
	require.NoError(t, err)
}

// TestAssetProofPathRejectsBranchV0Split verifies that unconfirmed split
// transitions must carry BranchV1 split commitment trees.
func TestAssetProofPathRejectsBranchV0Split(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	v0Split := newAssetProofPathVersionedSplitTransition(
		t, fixture.baseProof, testPrivateKey(t, 1), mssmt.BranchV0,
	)
	raw, err := v0Split.Bytes()
	require.NoError(t, err)

	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: raw,
		}},
	}
	_, err = path.Verify(context.Background(), &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	})
	require.ErrorContains(t, err, "split tree")
}

// TestAssetProofPathRoundTripAndVerify exercises the persistence boundary and
// the real local Taproot Assets proof verifier as one flow.
func TestAssetProofPathRoundTripAndVerify(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: fixture.transitionProof,
		}},
	}

	require.NoError(t, path.Validate())
	contentID, err := path.ContentID()
	require.NoError(t, err)
	require.NotEqual(t, tapsdk.Hash{}, contentID)

	encoded, err := path.MarshalBinary()
	require.NoError(t, err)
	encodedAgain, err := path.MarshalBinary()
	require.NoError(t, err)
	require.Equal(t, encoded, encodedAgain)

	var decoded ProofPath
	require.NoError(t, decoded.UnmarshalBinary(encoded))
	require.Equal(t, path, &decoded)
	decodedID, err := decoded.ContentID()
	require.NoError(t, err)
	require.Equal(t, contentID, decodedID)

	stepSummary, err := decoded.Steps[0].Summary()
	require.NoError(t, err)
	require.Equal(t, fixture.baseProof.OutPoint().String(),
		stepSummary.PreviousAnchorOutpoint.String())
	require.Equal(t, fixture.transition.OutPoint().String(),
		stepSummary.AnchorOutpoint.String())
	require.Equal(t, int64(330), stepSummary.AnchorValueSat)
	require.Equal(t, uint64(100), stepSummary.Amount)
	require.False(t, stepSummary.SplitAsset)

	verifier := &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	}
	summary, err := decoded.Verify(context.Background(), verifier)
	require.NoError(t, err)
	require.Equal(t, uint16(1), summary.Depth)
	require.Equal(t, contentID, summary.ContentID)
	require.Equal(t, stepSummary.AssetRef, summary.AssetRef)
	require.Equal(t, stepSummary.IssuanceID, summary.IssuanceID)
	require.Equal(t, stepSummary.ScriptKey, summary.ScriptKey)
	require.Equal(t, stepSummary.AnchorOutpoint, summary.AnchorOutpoint)
	require.Equal(t, stepSummary.AnchorValueSat, summary.AnchorValueSat)
	require.Equal(t, 1, verifier.calls)
	require.Equal(t, 1, verifier.unconfirmedCalls)
	require.Len(t, verifier.unconfirmedTransitions, 1)
	attestation := verifier.unconfirmedTransitions[0]
	require.Equal(t, uint16(0), attestation.StepIndex)
	require.Equal(t, stepSummary.PreviousAnchorOutpoint,
		attestation.PreviousAnchorOutpoint)
	require.Equal(t, []tapsdk.Outpoint{attestation.PreviousAnchorOutpoint},
		attestation.PreviousAnchorOutpoints)
	require.Equal(t, stepSummary.AnchorOutpoint, attestation.AnchorOutpoint)
	var anchorBytes bytes.Buffer
	require.NoError(t, fixture.transition.AnchorTx.Serialize(&anchorBytes))
	require.Equal(t, anchorBytes.Bytes(), attestation.AnchorTransaction)

	clone := decoded.Clone()
	require.Equal(t, &decoded, clone)
	clone.ConfirmedBaseProof[0] ^= 1
	clone.Steps[0].TransitionProof[0] ^= 1
	require.NotEqual(t, clone.ConfirmedBaseProof, decoded.ConfirmedBaseProof)
	require.NotEqual(t, clone.Steps[0].TransitionProof,
		decoded.Steps[0].TransitionProof)
	var nilPath *ProofPath
	require.Nil(t, nilPath.Clone())
}

// TestAssetProofPathAcceptsSplitSteps verifies the Ark tree case where the
// selected edge is a non-root output of a valid asset split.
func TestAssetProofPathAcceptsSplitSteps(t *testing.T) {
	t.Parallel()

	baseProofFile, baseProof, senderKey := newAssetProofPathBase(t)
	splitTransition := newAssetProofPathSplitTransition(
		t, baseProof, senderKey,
	)
	transitionProof, err := splitTransition.Bytes()
	require.NoError(t, err)

	path := &ProofPath{
		ConfirmedBaseProof: baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: transitionProof,
		}},
	}
	require.NoError(t, path.Validate())

	stepSummary, err := path.Steps[0].Summary()
	require.NoError(t, err)
	require.True(t, stepSummary.SplitAsset)
	require.Equal(t, uint64(40), stepSummary.Amount)
	require.Equal(t, int64(330), stepSummary.AnchorValueSat)

	summary, err := path.Verify(
		context.Background(), &testConfirmedProofVerifier{
			result: &ConfirmedProofVerification{
				AnchorAssetInventoryComplete: true,
			},
		},
	)
	require.NoError(t, err)
	require.Equal(t, uint64(40), summary.Amount)
	require.Equal(t, int64(330), summary.AnchorValueSat)
	require.Equal(t, splitTransition.OutPoint().String(),
		summary.AnchorOutpoint.String())

	incompleteRootWitness := mutateAssetProofPathTransition(
		t, transitionProof, func(p *proof.Proof) {
			rootAsset := &p.Asset.PrevWitnesses[0].
				SplitCommitment.RootAsset
			rootAsset.PrevWitnesses[0].TxWitness = nil
		},
	)
	incompletePath := path.Clone()
	incompletePath.Steps[0].TransitionProof = incompleteRootWitness
	require.ErrorContains(
		t, incompletePath.Validate(), "asset witness 0 is incomplete",
	)
}

func TestAssetProofPathMultiHopFromSplitChild(t *testing.T) {
	t.Parallel()

	baseProofFile, baseProof, senderKey := newAssetProofPathBase(t)
	splitTransition := newAssetProofPathSplitTransition(
		t, baseProof, senderKey,
	)
	// newAssetProofPathSplitTransition selects the 40-unit output locked to
	// test key 5. Spend that child again to prove a real two-hop chain.
	secondTransition := newAssetProofPathTransition(
		t, splitTransition, testPrivateKey(t, 5), testPrivateKey(t, 19),
	)
	splitBytes, err := splitTransition.Bytes()
	require.NoError(t, err)
	secondBytes, err := secondTransition.Bytes()
	require.NoError(t, err)

	path := &ProofPath{
		ConfirmedBaseProof: baseProofFile,
		Steps: []ProofPathStep{
			{TransitionProof: splitBytes},
			{TransitionProof: secondBytes},
		},
	}
	verifier := &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	}
	summary, err := path.Verify(context.Background(), verifier)
	require.NoError(t, err)
	require.Equal(t, uint16(2), summary.Depth)
	require.Equal(t, uint64(40), summary.Amount)
	require.Equal(t, outpointFromWire(secondTransition.OutPoint()),
		summary.AnchorOutpoint)
	require.Equal(t, 2, verifier.unconfirmedCalls)
	require.Equal(t, uint16(0),
		verifier.unconfirmedTransitions[0].StepIndex)
	require.Equal(t, uint16(1),
		verifier.unconfirmedTransitions[1].StepIndex)
}

// TestAssetProofPathAllowsBitcoinOnlyInputs verifies that connector and
// funding inputs don't become false asset predecessors.
func TestAssetProofPathAllowsBitcoinOnlyInputs(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	transitionProof := mutateAssetProofPathTransition(
		t, fixture.transitionProof, func(p *proof.Proof) {
			var connectorHash chainhash.Hash
			connectorHash[0] = 9
			p.AnchorTx.TxIn = append(p.AnchorTx.TxIn, &wire.TxIn{
				PreviousOutPoint: wire.OutPoint{
					Hash:  connectorHash,
					Index: 2,
				},
			})
		},
	)
	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: transitionProof,
		}},
	}
	require.NoError(t, path.Validate())

	summary, err := path.Verify(
		context.Background(), &testConfirmedProofVerifier{
			result: &ConfirmedProofVerification{
				AnchorAssetInventoryComplete: true,
			},
		},
	)
	require.NoError(t, err)
	require.Equal(t, uint16(1), summary.Depth)
}

// TestAssetProofPathRejectsHiddenCoAnchoredAsset proves that a valid
// inclusion proof isn't enough: the selected output must reconstruct exactly
// from the tracked asset and every disclosed alternate leaf.
func TestAssetProofPathRejectsHiddenCoAnchoredAsset(t *testing.T) {
	t.Parallel()

	baseProofFile, baseProof, senderKey := newAssetProofPathBase(t)
	transition := newAssetProofPathTransitionWithHiddenAsset(
		t, baseProof, senderKey, testPrivateKey(t, 3), true,
	)
	transitionProof, err := transition.Bytes()
	require.NoError(t, err)

	path := &ProofPath{
		ConfirmedBaseProof: baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: transitionProof,
		}},
	}
	require.NoError(t, path.Validate())

	_, err = path.Verify(
		context.Background(), &testConfirmedProofVerifier{
			result: &ConfirmedProofVerification{
				AnchorAssetInventoryComplete: true,
			},
		},
	)
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)
	require.ErrorContains(t, err, "selected output is not an isolated")
}

// TestAssetProofPathRejectsImmutableIdentityMutation proves that a signed,
// commitment-valid child cannot relabel the confirmed asset's immutable
// genesis or group parameters. In particular, native transition verification
// accepts several of these mutations because the witness PrevID still names
// the previous genesis ID.
func TestAssetProofPathRejectsImmutableIdentityMutation(t *testing.T) {
	t.Parallel()

	baseProofFile, baseProof, senderKey := newGroupedAssetProofPathBase(t)
	verifier := &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	}
	nativeContext := proof.VerifierCtx{
		GroupVerifier: func(*btcec.PublicKey) error { return nil },
	}
	validTransition := newAssetProofPathTransition(
		t, baseProof, senderKey, testPrivateKey(t, 3),
	)
	validTransitionBytes, err := validTransition.Bytes()
	require.NoError(t, err)
	validPath := &ProofPath{
		ConfirmedBaseProof: baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: validTransitionBytes,
		}},
	}
	_, err = validPath.Verify(context.Background(), verifier)
	require.NoError(t, err)

	testCases := []struct {
		name                 string
		mutate               func(*asset.Asset)
		errMsg               string
		nativeVerifierReject bool
	}{
		{
			name: "genesis",
			mutate: func(a *asset.Asset) {
				a.Genesis.Tag += "-mutated"
			},
			errMsg:               "selected asset genesis changed",
			nativeVerifierReject: true,
		},
		{
			name: "type",
			mutate: func(a *asset.Asset) {
				a.Genesis.Type = asset.Collectible
			},
			errMsg: "selected asset type changed",
		},
		{
			name: "group public key",
			mutate: func(a *asset.Asset) {
				require.NotNil(t, a.GroupKey)
				a.GroupKey.GroupPubKey = *testPrivateKey(t, 10).PubKey()
			},
			errMsg:               "selected asset group key changed",
			nativeVerifierReject: true,
		},
		{
			name: "group removed",
			mutate: func(a *asset.Asset) {
				a.GroupKey = nil
			},
			errMsg:               "selected asset group key changed",
			nativeVerifierReject: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			transition := newAssetProofPathTransitionWithMutator(
				t, baseProof, senderKey, testPrivateKey(t, 3), false,
				testCase.mutate,
			)
			if testCase.nativeVerifierReject {
				_, err := transition.Verify(
					context.Background(), &proof.AssetSnapshot{
						Asset:    baseProof.Asset.Copy(),
						OutPoint: baseProof.OutPoint(),
					}, assetProofPathChainLookup{}, nativeContext,
					proof.WithSkipChainVerification(),
				)
				require.ErrorContains(
					t, err, "asset id mismatch",
				)
			}

			transitionBytes, err := transition.Bytes()
			require.NoError(t, err)
			path := &ProofPath{
				ConfirmedBaseProof: baseProofFile,
				Steps: []ProofPathStep{{
					TransitionProof: transitionBytes,
				}},
			}
			require.NoError(t, path.Validate())

			_, err = path.Verify(context.Background(), verifier)
			require.ErrorIs(t, err, ErrProofPathInvalid)
			require.ErrorContains(t, err, testCase.errMsg)
		})
	}
}

// TestAssetProofPathRejectsSplitRootIdentityMutation applies the same
// continuity rule to the complete root asset embedded in a selected split
// leaf. The selected leaf alone is not sufficient to authenticate that root.
func TestAssetProofPathRejectsSplitRootIdentityMutation(t *testing.T) {
	t.Parallel()

	baseProofFile, baseProof, senderKey := newGroupedAssetProofPathBase(t)
	transition := newAssetProofPathSplitTransition(t, baseProof, senderKey)
	transitionBytes, err := transition.Bytes()
	require.NoError(t, err)
	validPath := &ProofPath{
		ConfirmedBaseProof: baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: transitionBytes,
		}},
	}
	_, err = validPath.Verify(
		context.Background(), &testConfirmedProofVerifier{
			result: &ConfirmedProofVerification{
				AnchorAssetInventoryComplete: true,
			},
		},
	)
	require.NoError(t, err)

	testCases := []struct {
		name   string
		mutate func(*asset.Asset)
		errMsg string
	}{
		{
			name: "genesis",
			mutate: func(root *asset.Asset) {
				root.Genesis.Tag += "-mutated"
			},
			errMsg: "split root asset genesis changed",
		},
		{
			name: "type",
			mutate: func(root *asset.Asset) {
				root.Genesis.Type = asset.Collectible
			},
			errMsg: "split root asset type changed",
		},
		{
			name: "group",
			mutate: func(root *asset.Asset) {
				require.NotNil(t, root.GroupKey)
				root.GroupKey.GroupPubKey = *testPrivateKey(t, 11).PubKey()
			},
			errMsg: "split root asset group key changed",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			mutated := mutateAssetProofPathTransition(
				t, transitionBytes, func(p *proof.Proof) {
					root := &p.Asset.PrevWitnesses[0].
						SplitCommitment.RootAsset
					testCase.mutate(root)
				},
			)
			path := &ProofPath{
				ConfirmedBaseProof: baseProofFile,
				Steps: []ProofPathStep{{
					TransitionProof: mutated,
				}},
			}
			require.NoError(t, path.Validate())

			_, err := path.Verify(
				context.Background(), &testConfirmedProofVerifier{
					result: &ConfirmedProofVerification{
						AnchorAssetInventoryComplete: true,
					},
				},
			)
			require.ErrorIs(t, err, ErrProofPathInvalid)
			require.ErrorContains(t, err, testCase.errMsg)
		})
	}
}

// TestAssetProofPathRejectsUnsafeTransitions checks the policy constraints
// that keep an unconfirmed path independently verifiable.
func TestAssetProofPathRejectsUnsafeTransitions(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	baseFile := func(t *testing.T) proof.File {
		var file proof.File
		require.NoError(t, file.Decode(bytes.NewReader(
			fixture.baseProofFile,
		)))
		return file
	}

	testCases := []struct {
		name   string
		mutate func(*proof.Proof)
		errMsg string
	}{
		{
			name: "v0 transition proof",
			mutate: func(p *proof.Proof) {
				p.Version = proof.TransitionV0
			},
			errMsg: "transition proof must be v1",
		},
		{
			name: "v0 asset",
			mutate: func(p *proof.Proof) {
				p.Asset.Version = asset.V0
			},
			errMsg: "transition asset must be v1",
		},
		{
			name: "absolute timelock",
			mutate: func(p *proof.Proof) {
				p.Asset.LockTime = 500
			},
			errMsg: "asset timelocks are unsupported",
		},
		{
			name: "relative timelock",
			mutate: func(p *proof.Proof) {
				p.Asset.RelativeLockTime = 3
			},
			errMsg: "asset timelocks are unsupported",
		},
		{
			name: "missing witness",
			mutate: func(p *proof.Proof) {
				p.Asset.PrevWitnesses[0].TxWitness = nil
			},
			errMsg: "asset witness 0 is incomplete",
		},
		{
			name: "additional asset input path",
			mutate: func(p *proof.Proof) {
				file := baseFile(t)
				p.AdditionalInputs = []proof.File{file}
			},
			errMsg: "asset merges and additional input paths",
		},
		{
			name: "duplicate asset predecessor",
			mutate: func(p *proof.Proof) {
				p.AnchorTx.TxIn = append(
					p.AnchorTx.TxIn, &wire.TxIn{
						PreviousOutPoint: p.PrevOut,
					},
				)
			},
			errMsg: "asset predecessor exactly once",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			step := mutateAssetProofPathTransition(
				t, fixture.transitionProof, testCase.mutate,
			)
			path := &ProofPath{
				ConfirmedBaseProof: fixture.baseProofFile,
				Steps: []ProofPathStep{{
					TransitionProof: step,
				}},
			}

			err := path.Validate()
			require.ErrorContains(t, err, testCase.errMsg)
		})
	}
}

// TestAssetProofPathVerifierFailsClosed covers the external trust boundary
// and verifies that witness tampering is still detected locally.
func TestAssetProofPathVerifierFailsClosed(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: fixture.transitionProof,
		}},
	}

	testCases := []struct {
		name     string
		verifier ConfirmedProofVerifier
		target   error
	}{
		{
			name: "nil verifier",
		},
		{
			name:     "missing unconfirmed anchor verifier",
			verifier: confirmedOnlyProofVerifier{},
			target:   ErrProofPathUnconfirmedAnchor,
		},
		{
			name: "unconfirmed anchor rejection",
			verifier: &testConfirmedProofVerifier{
				result: &ConfirmedProofVerification{
					AnchorAssetInventoryComplete: true,
				},
				unconfirmedErr: errors.New("unsigned Ark input"),
			},
			target: ErrProofPathUnconfirmedAnchor,
		},
		{
			name: "unknown inventory",
			verifier: &testConfirmedProofVerifier{
				result: &ConfirmedProofVerification{},
			},
			target: ErrProofPathUnknownPassiveAssets,
		},
		{
			name: "nil inventory result",
			verifier: &testConfirmedProofVerifier{
				result: nil,
			},
			target: ErrProofPathUnknownPassiveAssets,
		},
		{
			name: "known passive asset",
			verifier: &testConfirmedProofVerifier{
				result: &ConfirmedProofVerification{
					AnchorAssetInventoryComplete: true,
					PassiveAssetCount:            1,
				},
			},
			target: ErrProofPathPassiveAssets,
		},
		{
			name: "base verification failure",
			verifier: &testConfirmedProofVerifier{
				err: errors.New("backend unavailable"),
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := path.Verify(
				context.Background(), testCase.verifier,
			)
			require.Error(t, err)
			if testCase.target != nil {
				require.ErrorIs(t, err, testCase.target)
			}
		})
	}

	tamperedWitness := mutateAssetProofPathTransition(
		t, fixture.transitionProof, func(p *proof.Proof) {
			p.Asset.PrevWitnesses[0].TxWitness[0][0] ^= 1
		},
	)
	tamperedPath := path.Clone()
	tamperedPath.Steps[0].TransitionProof = tamperedWitness
	_, err := tamperedPath.Verify(
		context.Background(), &testConfirmedProofVerifier{
			result: &ConfirmedProofVerification{
				AnchorAssetInventoryComplete: true,
			},
		},
	)
	require.ErrorContains(t, err, "verify unconfirmed step 0")

	// A repeated step no longer chains off the first step's tip, so the
	// second step's witness binding fails.
	brokenChain := path.Clone()
	brokenChain.Steps = append(brokenChain.Steps, brokenChain.Steps[0])
	_, err = brokenChain.Verify(
		context.Background(), &testConfirmedProofVerifier{
			result: &ConfirmedProofVerification{
				AnchorAssetInventoryComplete: true,
			},
		},
	)
	require.ErrorContains(t, err, "verify step 1 input binding")
}

// TestAssetProofPathEncodingRejectsCorruption checks that decode is bounded,
// checksummed, and leaves the receiver untouched on every error.
func TestAssetProofPathEncodingRejectsCorruption(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: fixture.transitionProof,
		}},
	}
	encoded, err := path.MarshalBinary()
	require.NoError(t, err)

	badChecksum := cloneBytes(encoded)
	badChecksum[len(badChecksum)-1] ^= 1
	unknownFormat := cloneBytes(encoded)
	binary.BigEndian.PutUint16(
		unknownFormat[len(assetProofPathMagic):], 99,
	)
	recomputeAssetProofPathChecksum(unknownFormat)
	badMagic := cloneBytes(encoded)
	badMagic[0] ^= 1
	recomputeAssetProofPathChecksum(badMagic)
	trailingByte := append(cloneBytes(encoded), 0)
	recomputeAssetProofPathChecksum(trailingByte)

	testCases := []struct {
		name    string
		encoded []byte
		target  error
	}{
		{
			name:    "truncated",
			encoded: encoded[:assetProofPathHeaderSize],
			target:  ErrProofPathInvalid,
		},
		{
			name:    "checksum",
			encoded: badChecksum,
			target:  ErrProofPathInvalid,
		},
		{
			name:    "format",
			encoded: unknownFormat,
			target:  ErrProofPathUnknownFormat,
		},
		{
			name:    "magic",
			encoded: badMagic,
			target:  ErrProofPathInvalid,
		},
		{
			name:    "trailing byte",
			encoded: trailingByte,
			target:  ErrProofPathInvalid,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			receiver := ProofPath{
				ConfirmedBaseProof: []byte("unchanged"),
			}
			err := receiver.UnmarshalBinary(testCase.encoded)
			require.ErrorIs(t, err, testCase.target)
			require.Equal(
				t, []byte("unchanged"), receiver.ConfirmedBaseProof,
			)
			require.Nil(t, receiver.Steps)
		})
	}

	tooDeep := path.Clone()
	tooDeep.Steps = make(
		[]ProofPathStep, ProofPathMaxDepth+1,
	)
	for i := range tooDeep.Steps {
		tooDeep.Steps[i].TransitionProof = fixture.transitionProof
	}
	require.ErrorContains(t, tooDeep.Validate(), "path depth")

	oversized := path.Clone()
	oversized.Steps[0].TransitionProof = make(
		[]byte, ProofPathMaxStepSize+1,
	)
	require.ErrorContains(t, oversized.Validate(), "transition proof exceeds")
}

type assetProofPathFixture struct {
	baseProofFile   []byte
	baseProof       *proof.Proof
	transitionProof []byte
	transition      *proof.Proof
}

func newAssetProofPathFixture(t *testing.T) *assetProofPathFixture {
	t.Helper()

	baseProofFile, baseProof, senderKey := newAssetProofPathBase(t)
	transition := newAssetProofPathTransition(
		t, baseProof, senderKey, testPrivateKey(t, 3),
	)
	transitionProof, err := transition.Bytes()
	require.NoError(t, err)

	previous := &proof.AssetSnapshot{
		Asset:    baseProof.Asset.Copy(),
		OutPoint: baseProof.OutPoint(),
	}
	_, err = transition.Verify(
		context.Background(), previous, assetProofPathChainLookup{},
		proof.VerifierCtx{},
		proof.WithSkipChainVerification(),
	)
	require.NoError(t, err)

	return &assetProofPathFixture{
		baseProofFile:   baseProofFile,
		baseProof:       baseProof,
		transitionProof: transitionProof,
		transition:      transition,
	}
}

func newAssetProofPathBase(t *testing.T) ([]byte, *proof.Proof,
	*btcec.PrivateKey) {

	return newAssetProofPathBaseWithGroup(t, false)
}

func newGroupedAssetProofPathBase(t *testing.T) ([]byte, *proof.Proof,
	*btcec.PrivateKey) {

	return newAssetProofPathBaseWithGroup(t, true)
}

func newAssetProofPathBaseWithGroup(t *testing.T, grouped bool) (
	[]byte, *proof.Proof, *btcec.PrivateKey) {

	return newAssetProofPathBaseVariant(t, grouped, 2)
}

// newAssetProofPathSecondBase mints the same asset under a different
// anchor internal key, so the two bases share an identity but sit at
// distinct outpoints — the shape two boarded outputs of one asset have.
func newAssetProofPathSecondBase(t *testing.T) ([]byte, *proof.Proof,
	*btcec.PrivateKey) {

	return newAssetProofPathBaseVariant(t, false, 7)
}

func newAssetProofPathBaseVariant(t *testing.T, grouped bool,
	internalKeyIndex byte) ([]byte, *proof.Proof, *btcec.PrivateKey) {

	t.Helper()

	senderKey := testPrivateKey(t, 1)
	internalKey := testPrivateKey(t, internalKeyIndex)
	var genesisHash chainhash.Hash
	genesisHash[0] = 1
	genesis := asset.Genesis{
		FirstPrevOut: wire.OutPoint{
			Hash:  genesisHash,
			Index: 1,
		},
		Tag:         "asset-proof-path",
		OutputIndex: 0,
		Type:        asset.Normal,
	}
	amount := uint64(100)
	var groupKey *asset.GroupKey
	if grouped {
		protoAsset, err := asset.New(
			genesis, amount, 0, 0,
			asset.NewScriptKeyBip86(keychain.KeyDescriptor{
				PubKey: senderKey.PubKey(),
			}), nil, asset.WithAssetVersion(asset.V1),
		)
		require.NoError(t, err)
		groupKey, _ = asset.RandGroupKeyWithSigner(
			t, testPrivateKey(t, 9), genesis, protoAsset,
		)
	}
	commitmentVersion := commitment.TapCommitmentV2
	tapCommitment, assets, err := commitment.Mint(
		&commitmentVersion, genesis, groupKey, &commitment.AssetDetails{
			Version: asset.V1,
			Type:    asset.Normal,
			ScriptKey: keychain.KeyDescriptor{
				PubKey: senderKey.PubKey(),
			},
			Amount: &amount,
		},
	)
	require.NoError(t, err)
	require.Len(t, assets, 1)

	anchorTx := assetProofPathAnchorTx(
		t, genesis.FirstPrevOut, internalKey.PubKey(), tapCommitment,
	)
	block := assetProofPathBlock(anchorTx)
	proofs, err := proof.NewMintingBlobs(
		&proof.MintParams{
			BaseProofParams: proof.BaseProofParams{
				Block:            block,
				BlockHeight:      100,
				Tx:               anchorTx,
				TxIndex:          0,
				OutputIndex:      0,
				InternalKey:      internalKey.PubKey(),
				TaprootAssetRoot: tapCommitment,
			},
			GenesisPoint: genesis.FirstPrevOut,
		}, proof.MockVerifierCtx,
		proof.WithGenOption(proof.WithVersion(proof.TransitionV1)),
	)
	require.NoError(t, err)

	key := asset.ToSerialized(assets[0].ScriptKey.PubKey)
	baseProof, ok := proofs[key]
	require.True(t, ok)
	baseProofFile, err := proof.EncodeAsProofFile(baseProof)
	require.NoError(t, err)
	var proofFile proof.File
	require.NoError(t, proofFile.Decode(bytes.NewReader(baseProofFile)))
	_, err = proofFile.Verify(context.Background(), proof.MockVerifierCtx)
	require.NoError(t, err)

	return baseProofFile, baseProof, senderKey
}

func newAssetProofPathTransition(t *testing.T, previous *proof.Proof,
	spendKey, recipientKey *btcec.PrivateKey) *proof.Proof {

	return newAssetProofPathTransitionWithHiddenAsset(
		t, previous, spendKey, recipientKey, false,
	)
}

func newAssetProofPathTransitionWithHiddenAsset(t *testing.T,
	previous *proof.Proof, spendKey, recipientKey *btcec.PrivateKey,
	hiddenAsset bool) *proof.Proof {

	return newAssetProofPathTransitionWithMutator(
		t, previous, spendKey, recipientKey, hiddenAsset, nil,
	)
}

func newAssetProofPathTransitionWithMutator(t *testing.T,
	previous *proof.Proof, spendKey, recipientKey *btcec.PrivateKey,
	hiddenAsset bool, mutate func(*asset.Asset)) *proof.Proof {

	t.Helper()

	newAsset := previous.Asset.Copy()
	newAsset.ScriptKey = asset.NewScriptKeyBip86(keychain.KeyDescriptor{
		PubKey: recipientKey.PubKey(),
	})
	if mutate != nil {
		mutate(newAsset)
	}
	previousID := &asset.PrevID{
		OutPoint: previous.OutPoint(),
		ID:       previous.Asset.ID(),
		ScriptKey: asset.ToSerialized(
			previous.Asset.ScriptKey.PubKey,
		),
	}
	newAsset.PrevWitnesses = []asset.Witness{{
		PrevID: previousID,
	}}

	inputs := commitment.InputSet{
		*previousID: &previous.Asset,
	}
	virtualTx, _, err := tapscript.VirtualTx(newAsset, inputs)
	require.NoError(t, err)
	virtualTx = asset.VirtualTxWithInput(
		virtualTx, newAsset.LockTime, newAsset.RelativeLockTime, 0, nil,
	)
	sigHash, err := tapscript.InputKeySpendSigHash(
		virtualTx, &previous.Asset, newAsset, 0,
		txscript.SigHashDefault,
	)
	require.NoError(t, err)
	signingKey := spendKey
	tweakedSpendKey := txscript.TweakTaprootPrivKey(*spendKey, nil)
	if bytes.Equal(
		schnorr.SerializePubKey(tweakedSpendKey.PubKey()),
		schnorr.SerializePubKey(previous.Asset.ScriptKey.PubKey),
	) {

		signingKey = tweakedSpendKey
	} else {
		require.Equal(t,
			schnorr.SerializePubKey(spendKey.PubKey()),
			schnorr.SerializePubKey(previous.Asset.ScriptKey.PubKey),
		)
	}
	signature, err := schnorr.Sign(signingKey, sigHash)
	require.NoError(t, err)
	newAsset.PrevWitnesses[0].TxWitness = wire.TxWitness{
		signature.Serialize(),
	}

	assetCommitment, err := commitment.NewAssetCommitment(newAsset)
	require.NoError(t, err)
	commitmentVersion := commitment.TapCommitmentV2
	tapCommitment, err := commitment.NewTapCommitment(
		&commitmentVersion, assetCommitment,
	)
	require.NoError(t, err)
	spentAsset, err := asset.MakeSpentAsset(newAsset.PrevWitnesses[0])
	require.NoError(t, err)
	require.NoError(t, tapCommitment.MergeAltLeaves(
		asset.ToAltLeaves([]*asset.Asset{spentAsset}),
	))
	spenders, err := asset.CollectSpenders(newAsset)
	require.NoError(t, err)
	require.NoError(t, tapCommitment.MergeAltLeaves(spenders))
	if hiddenAsset {
		hiddenGenesis := asset.Genesis{
			FirstPrevOut: previous.OutPoint(),
			Tag:          "hidden-co-anchored-asset",
			OutputIndex:  0,
			Type:         asset.Normal,
		}
		hiddenAmount := uint64(1)
		hiddenTapCommitment, _, err := commitment.Mint(
			&commitmentVersion, hiddenGenesis, nil,
			&commitment.AssetDetails{
				Version: asset.V1,
				Type:    asset.Normal,
				ScriptKey: keychain.KeyDescriptor{
					PubKey: testPrivateKey(t, 8).PubKey(),
				},
				Amount: &hiddenAmount,
			},
		)
		require.NoError(t, err)
		require.NoError(t, tapCommitment.Merge(hiddenTapCommitment))
	}

	anchorTx := assetProofPathAnchorTx(
		t, previous.OutPoint(), recipientKey.PubKey(), tapCommitment,
	)
	transition, err := proof.CreateTransitionProof(
		previous.OutPoint(), &proof.TransitionParams{
			BaseProofParams: proof.BaseProofParams{
				Block:            assetProofPathBlock(anchorTx),
				Tx:               anchorTx,
				TxIndex:          0,
				OutputIndex:      0,
				InternalKey:      recipientKey.PubKey(),
				TaprootAssetRoot: tapCommitment,
			},
			NewAsset: newAsset,
		}, proof.WithVersion(proof.TransitionV1),
	)
	require.NoError(t, err)

	return transition
}

func newAssetProofPathSplitTransition(t *testing.T, previous *proof.Proof,
	spendKey *btcec.PrivateKey) *proof.Proof {

	t.Helper()

	return newAssetProofPathVersionedSplitTransition(
		t, previous, spendKey, mssmt.BranchV1,
	)
}

func newAssetProofPathVersionedSplitTransition(t *testing.T,
	previous *proof.Proof, spendKey *btcec.PrivateKey,
	branchVersion mssmt.BranchVersion) *proof.Proof {

	t.Helper()

	rootKey := testPrivateKey(t, 4)
	selectedKey := testPrivateKey(t, 5)
	rootLocator := &commitment.SplitLocator{
		OutputIndex:  0,
		AssetID:      previous.Asset.ID(),
		ScriptKey:    asset.ToSerialized(rootKey.PubKey()),
		Amount:       60,
		AssetVersion: asset.V1,
	}
	selectedLocator := &commitment.SplitLocator{
		OutputIndex:  1,
		AssetID:      previous.Asset.ID(),
		ScriptKey:    asset.ToSerialized(selectedKey.PubKey()),
		Amount:       40,
		AssetVersion: asset.V1,
	}
	splitCommitment, err := commitment.NewVersionedSplitCommitment(
		context.Background(), branchVersion,
		[]commitment.SplitCommitmentInput{{
			Asset:    &previous.Asset,
			OutPoint: previous.OutPoint(),
		}}, rootLocator, selectedLocator,
	)
	require.NoError(t, err)

	rootAsset := splitCommitment.RootAsset
	rootSplit := splitCommitment.SplitAssets[*rootLocator]
	rootLocatorProof := &rootSplit.PrevWitnesses[0].SplitCommitment.Proof
	selectedAsset := &splitCommitment.SplitAssets[*selectedLocator].Asset
	signAssetProofPathTransition(
		t, previous, rootAsset, spendKey, []*asset.Asset{selectedAsset},
	)

	selectedAssetNoProof := selectedAsset.Copy()
	selectedAssetNoProof.PrevWitnesses[0].SplitCommitment = nil
	rootAssetCommitment, err := commitment.NewAssetCommitment(rootAsset)
	require.NoError(t, err)
	selectedAssetCommitment, err := commitment.NewAssetCommitment(
		selectedAssetNoProof,
	)
	require.NoError(t, err)
	commitmentVersion := commitment.TapCommitmentV2
	rootTapCommitment, err := commitment.NewTapCommitment(
		&commitmentVersion, rootAssetCommitment,
	)
	require.NoError(t, err)
	selectedTapCommitment, err := commitment.NewTapCommitment(
		&commitmentVersion, selectedAssetCommitment,
	)
	require.NoError(t, err)

	spentAsset, err := asset.MakeSpentAsset(rootAsset.PrevWitnesses[0])
	require.NoError(t, err)
	require.NoError(t, rootTapCommitment.MergeAltLeaves(
		asset.ToAltLeaves([]*asset.Asset{spentAsset}),
	))
	spenders, err := asset.CollectSpenders(rootAsset)
	require.NoError(t, err)
	require.NoError(t, rootTapCommitment.MergeAltLeaves(spenders))

	rootInternalKey := testPrivateKey(t, 6).PubKey()
	selectedInternalKey := testPrivateKey(t, 7).PubKey()
	anchorTx := &wire.MsgTx{
		Version: 3,
		TxIn: []*wire.TxIn{{
			PreviousOutPoint: previous.OutPoint(),
		}},
		TxOut: []*wire.TxOut{
			assetProofPathAnchorOutput(
				t, rootInternalKey, rootTapCommitment,
			),
			assetProofPathAnchorOutput(
				t, selectedInternalKey, selectedTapCommitment,
			),
		},
	}

	_, selectedInRootProof, err := rootTapCommitment.Proof(
		selectedAsset.TapCommitmentKey(),
		selectedAsset.AssetCommitmentKey(),
	)
	require.NoError(t, err)

	transition, err := proof.CreateTransitionProof(
		previous.OutPoint(), &proof.TransitionParams{
			BaseProofParams: proof.BaseProofParams{
				Block:            assetProofPathBlock(anchorTx),
				Tx:               anchorTx,
				TxIndex:          0,
				OutputIndex:      1,
				InternalKey:      selectedInternalKey,
				TaprootAssetRoot: selectedTapCommitment,
				ExclusionProofs: []proof.TaprootProof{{
					OutputIndex: 0,
					InternalKey: rootInternalKey,
					CommitmentProof: &proof.CommitmentProof{
						Proof: *selectedInRootProof,
					},
				}},
			},
			NewAsset:             selectedAsset,
			RootOutputIndex:      0,
			RootInternalKey:      rootInternalKey,
			RootTaprootAssetTree: rootTapCommitment,
			RootLocatorProof:     rootLocatorProof,
		}, proof.WithVersion(proof.TransitionV1),
	)
	require.NoError(t, err)

	return transition
}

func signAssetProofPathTransition(t *testing.T, previous *proof.Proof,
	rootAsset *asset.Asset, spendKey *btcec.PrivateKey,
	splitAssets []*asset.Asset) {

	t.Helper()

	inputs := commitment.InputSet{}
	for _, witness := range rootAsset.PrevWitnesses {
		require.NotNil(t, witness.PrevID)
		inputs[*witness.PrevID] = &previous.Asset
	}
	virtualTx, _, err := tapscript.VirtualTx(rootAsset, inputs)
	require.NoError(t, err)
	virtualTx = asset.VirtualTxWithInput(
		virtualTx, rootAsset.LockTime, rootAsset.RelativeLockTime, 0,
		nil,
	)
	sigHash, err := tapscript.InputKeySpendSigHash(
		virtualTx, &previous.Asset, rootAsset, 0,
		txscript.SigHashDefault,
	)
	require.NoError(t, err)
	tweakedSpendKey := txscript.TweakTaprootPrivKey(*spendKey, nil)
	signature, err := schnorr.Sign(tweakedSpendKey, sigHash)
	require.NoError(t, err)
	witness := wire.TxWitness{signature.Serialize()}
	rootAsset.PrevWitnesses[0].TxWitness = witness

	for _, splitAsset := range splitAssets {
		splitWitness := splitAsset.PrevWitnesses[0].SplitCommitment
		require.NotNil(t, splitWitness)
		splitWitness.RootAsset.PrevWitnesses[0].TxWitness = witness
	}
}

func assetProofPathAnchorTx(t *testing.T, previous wire.OutPoint,
	internalKey *btcec.PublicKey,
	tapCommitment *commitment.TapCommitment) *wire.MsgTx {

	t.Helper()

	return &wire.MsgTx{
		Version: 3,
		TxIn: []*wire.TxIn{{
			PreviousOutPoint: previous,
			Sequence:         0,
		}},
		TxOut: []*wire.TxOut{
			assetProofPathAnchorOutput(t, internalKey, tapCommitment),
		},
	}
}

func assetProofPathAnchorOutput(t *testing.T,
	internalKey *btcec.PublicKey,
	tapCommitment *commitment.TapCommitment) *wire.TxOut {

	t.Helper()

	tapscriptRoot := tapCommitment.TapscriptRoot(nil)
	outputKey := txscript.ComputeTaprootOutputKey(
		internalKey, tapscriptRoot[:],
	)
	outputScript, err := txscript.PayToTaprootScript(outputKey)
	require.NoError(t, err)

	return &wire.TxOut{
		Value:    330,
		PkScript: outputScript,
	}
}

func assetProofPathBlock(anchorTx *wire.MsgTx) *wire.MsgBlock {
	tree := blockchain.BuildMerkleTreeStore(
		[]*btcutil.Tx{btcutil.NewTx(anchorTx)}, false,
	)
	merkleRoot := tree[len(tree)-1]

	return &wire.MsgBlock{
		Header: wire.BlockHeader{
			MerkleRoot: *merkleRoot,
		},
		Transactions: []*wire.MsgTx{anchorTx},
	}
}

func testPrivateKey(t *testing.T, value byte) *btcec.PrivateKey {
	t.Helper()

	keyBytes := make([]byte, 32)
	keyBytes[len(keyBytes)-1] = value
	privateKey, _ := btcec.PrivKeyFromBytes(keyBytes)
	return privateKey
}

func mutateAssetProofPathTransition(t *testing.T, rawProof []byte,
	mutate func(*proof.Proof)) []byte {

	t.Helper()

	transition, err := proof.Decode(rawProof)
	require.NoError(t, err)
	mutate(transition)
	mutated, err := transition.Bytes()
	require.NoError(t, err)
	return mutated
}

func recomputeAssetProofPathChecksum(encoded []byte) {
	bodyEnd := len(encoded) - assetProofPathChecksumSize
	checksum := sha256.Sum256(encoded[:bodyEnd])
	copy(encoded[bodyEnd:], checksum[:])
}

type testConfirmedProofVerifier struct {
	result                 *ConfirmedProofVerification
	err                    error
	calls                  int
	unconfirmedErr         error
	unconfirmedCalls       int
	unconfirmedTransitions []UnconfirmedAnchorVerification
}

func (v *testConfirmedProofVerifier) VerifyConfirmedProof(
	ctx context.Context,
	proofFileBytes []byte) (*ConfirmedProofVerification, error) {

	v.calls++
	if v.err != nil {
		return nil, v.err
	}
	if v.result == nil {
		return nil, nil
	}

	var proofFile proof.File
	if err := proofFile.Decode(bytes.NewReader(proofFileBytes)); err != nil {
		return nil, err
	}
	if _, err := proofFile.Verify(
		ctx, proof.MockVerifierCtx,
	); err != nil {
		return nil, err
	}

	result := *v.result
	return &result, nil
}

func (v *testConfirmedProofVerifier) VerifyUnconfirmedAnchor(
	_ context.Context, transition UnconfirmedAnchorVerification) error {

	v.unconfirmedCalls++
	transition.AnchorTransaction = bytes.Clone(transition.AnchorTransaction)
	v.unconfirmedTransitions = append(v.unconfirmedTransitions, transition)
	return v.unconfirmedErr
}

type confirmedOnlyProofVerifier struct{}

func (confirmedOnlyProofVerifier) VerifyConfirmedProof(
	context.Context, []byte) (*ConfirmedProofVerification, error) {

	return &ConfirmedProofVerification{
		AnchorAssetInventoryComplete: true,
	}, nil
}

// TestDeriveConfirmedProofInventory checks that a confirmed tip proves its
// anchor inventory complete only when the anchor holds nothing else.
func TestDeriveConfirmedProofInventory(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	transfer, err := proof.NewFile(
		proof.V0, *fixture.baseProof, *fixture.transition,
	)
	require.NoError(t, err)
	var transferFile bytes.Buffer
	require.NoError(t, transfer.Encode(&transferFile))

	complete := &ConfirmedProofVerification{
		AnchorAssetInventoryComplete: true,
	}
	testCases := []struct {
		name      string
		proofFile []byte
		target    error
	}{
		{
			name:      "isolated issuance",
			proofFile: fixture.baseProofFile,
		},
		{
			name:      "isolated transfer with alternate leaves",
			proofFile: transferFile.Bytes(),
		},
		{
			name:      "co-anchored asset",
			proofFile: newCoAnchoredAssetProofFile(t),
			target:    ErrProofPathPassiveAssets,
		},
		{
			name:      "malformed proof file",
			proofFile: []byte("not a proof file"),
			target:    ErrProofPathInvalid,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			inventory, err := DeriveConfirmedProofInventory(
				testCase.proofFile,
			)
			if testCase.target != nil {
				require.ErrorIs(t, err, testCase.target)
				require.Nil(t, inventory)

				return
			}
			require.NoError(t, err)
			require.Equal(t, complete, inventory)
		})
	}
}

// TestAssetProofPathChainOnlyVerifier checks that a verifier which only
// checks the proof chain completes a path with the derived inventory.
func TestAssetProofPathChainOnlyVerifier(t *testing.T) {
	t.Parallel()

	fixture := newAssetProofPathFixture(t)
	path := &ProofPath{
		ConfirmedBaseProof: fixture.baseProofFile,
		Steps: []ProofPathStep{{
			TransitionProof: fixture.transitionProof,
		}},
	}

	summary, err := path.Verify(
		context.Background(), chainOnlyProofVerifier{},
	)
	require.NoError(t, err)
	require.Equal(t, fixture.transition.Asset.Amount, summary.Amount)
}

// chainOnlyProofVerifier verifies the proof chain and derives the anchor
// inventory from the proof, as a verifier without wallet access must.
type chainOnlyProofVerifier struct{}

func (chainOnlyProofVerifier) VerifyConfirmedProof(ctx context.Context,
	proofFileBytes []byte) (*ConfirmedProofVerification, error) {

	var proofFile proof.File
	err := proofFile.Decode(bytes.NewReader(proofFileBytes))
	if err != nil {
		return nil, err
	}
	if _, err := proofFile.Verify(ctx, proof.MockVerifierCtx); err != nil {
		return nil, err
	}

	return DeriveConfirmedProofInventory(proofFileBytes)
}

func (chainOnlyProofVerifier) VerifyUnconfirmedAnchor(context.Context,
	UnconfirmedAnchorVerification) error {

	return nil
}

// newCoAnchoredAssetProofFiles mints two assets into one anchor output and
// returns both proof files.
func newCoAnchoredAssetProofFiles(t *testing.T) [][]byte {
	t.Helper()

	var genesisHash chainhash.Hash
	genesisHash[0] = 2
	genesis := asset.Genesis{
		FirstPrevOut: wire.OutPoint{
			Hash:  genesisHash,
			Index: 1,
		},
		Tag:         "co-anchored",
		OutputIndex: 0,
		Type:        asset.Normal,
	}
	amount := uint64(100)
	details := func(key byte) *commitment.AssetDetails {
		return &commitment.AssetDetails{
			Version: asset.V1,
			Type:    asset.Normal,
			ScriptKey: keychain.KeyDescriptor{
				PubKey: testPrivateKey(t, key).PubKey(),
			},
			Amount: &amount,
		}
	}
	commitmentVersion := commitment.TapCommitmentV2
	tapCommitment, assets, err := commitment.Mint(
		&commitmentVersion, genesis, nil, details(1), details(5),
	)
	require.NoError(t, err)
	require.Len(t, assets, 2)

	internalKey := testPrivateKey(t, 2)
	anchorTx := assetProofPathAnchorTx(
		t, genesis.FirstPrevOut, internalKey.PubKey(), tapCommitment,
	)
	proofs, err := proof.NewMintingBlobs(
		&proof.MintParams{
			BaseProofParams: proof.BaseProofParams{
				Block:            assetProofPathBlock(anchorTx),
				BlockHeight:      100,
				Tx:               anchorTx,
				TxIndex:          0,
				OutputIndex:      0,
				InternalKey:      internalKey.PubKey(),
				TaprootAssetRoot: tapCommitment,
			},
			GenesisPoint: genesis.FirstPrevOut,
		}, proof.MockVerifierCtx,
		proof.WithGenOption(proof.WithVersion(proof.TransitionV1)),
	)
	require.NoError(t, err)

	files := make([][]byte, 0, len(assets))
	for _, minted := range assets {
		tip, ok := proofs[asset.ToSerialized(minted.ScriptKey.PubKey)]
		require.True(t, ok)
		proofFile, err := proof.EncodeAsProofFile(tip)
		require.NoError(t, err)
		files = append(files, proofFile)
	}

	return files
}

// newCoAnchoredAssetProofFile mints two assets into one anchor output and
// returns the proof file of the first, which discloses only that asset.
func newCoAnchoredAssetProofFile(t *testing.T) []byte {
	t.Helper()

	return newCoAnchoredAssetProofFiles(t)[0]
}

// TestDeriveConfirmedAnchorInventory verifies that multi-leaf confirmed anchor
// inventory verification accepts the complete set of proofs sharing one anchor
// output and rejects incomplete, duplicated, or mismatched sets.
func TestDeriveConfirmedAnchorInventory(t *testing.T) {
	t.Parallel()

	coFiles := newCoAnchoredAssetProofFiles(t)
	fixture := newAssetProofPathFixture(t)

	complete := &ConfirmedProofVerification{
		AnchorAssetInventoryComplete: true,
	}

	inv, err := DeriveConfirmedAnchorInventory(coFiles)
	require.NoError(t, err)
	require.Equal(t, complete, inv)

	// Missing one leaf fails passive-asset isolation.
	_, err = DeriveConfirmedAnchorInventory(coFiles[:1])
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)

	// Empty list is rejected.
	_, err = DeriveConfirmedAnchorInventory(nil)
	require.ErrorIs(t, err, ErrProofPathInvalid)

	// Duplicate leaf proof is rejected.
	_, err = DeriveConfirmedAnchorInventory([][]byte{coFiles[0], coFiles[0]})
	require.ErrorIs(t, err, ErrProofPathInvalid)

	// Proofs from different anchor outpoints are rejected.
	_, err = DeriveConfirmedAnchorInventory(
		[][]byte{coFiles[0], fixture.baseProofFile},
	)
	require.ErrorIs(t, err, ErrProofPathInvalid)
}

// TestVerifyAnchorProofPathsSharedAnchor verifies that VerifyAnchorProofPaths
// validates a multi-leaf unconfirmed anchor when all leaves are supplied,
// rejects omission of a leaf at the tip, and allows a single-leaf child whose
// intermediate ancestor held multiple leaves.
func TestVerifyAnchorProofPathsSharedAnchor(t *testing.T) {
	t.Parallel()

	// Build two confirmed base proofs on separate anchors, then spend both
	// into one shared unconfirmed anchor output (mirroring a multi-issuance
	// batch output), and then spend just the first into an isolated child
	// output (mirroring a single-issuance VTXO leaf).
	baseFile1, baseProof1, key1 := newAssetProofPathBase(t)
	baseFile2, baseProof2, key2 := newAssetProofPathBaseWithSeed(t, 11)

	sharedInternal := testPrivateKey(t, 30)
	childKey1 := testPrivateKey(t, 31)
	childKey2 := testPrivateKey(t, 32)
	leafKey1 := testPrivateKey(t, 33)

	// Step 0: spend baseProof1 and baseProof2 into one shared output (idx 0).
	buildSingleVPkt := func(in *proof.Proof, inKey *btcec.PrivateKey,
		outKey *btcec.PublicKey, anchorInternal *btcec.PublicKey) *tappsbt.VPacket {

		bip86SK := asset.NewScriptKeyBip86(keychain.KeyDescriptor{
			PubKey: outKey,
		})
		alloc := &tapsend.Allocation{
			Type:         tapsend.CommitAllocationToRemote,
			OutputIndex:  0,
			InternalKey:  anchorInternal,
			GenScriptKey: tapsend.StaticScriptKeyGen(bip86SK),
			Amount:       in.Asset.Amount,
			AssetVersion: asset.V1,
			BtcAmount:    1000,
		}
		pkts, err := tapsend.DistributeCoins(
			[]*proof.Proof{in}, []*tapsend.Allocation{alloc},
			&address.RegressionNetTap, true, tappsbt.V1,
		)
		require.NoError(t, err)
		require.Len(t, pkts, 1)
		require.NoError(t, tapsend.PrepareOutputAssets(t.Context(), pkts[0]))

		// Sign key-path spend over the virtual transaction.
		vOut := pkts[0].Outputs[0]
		inAsset := in.Asset.Copy()
		vTx, _, err := tapscript.VirtualTx(
			vOut.Asset, commitment.InputSet{
				pkts[0].Inputs[0].PrevID: inAsset,
			},
		)
		require.NoError(t, err)
		sigHash, err := tapscript.InputKeySpendSigHash(
			vTx, inAsset, vOut.Asset, 0, txscript.SigHashDefault,
		)
		require.NoError(t, err)
		sig, err := schnorr.Sign(
			txscript.TweakTaprootPrivKey(*inKey, nil), sigHash,
		)
		require.NoError(t, err)
		vOut.Asset.PrevWitnesses[0].TxWitness = wire.TxWitness{sig.Serialize()}

		return pkts[0]
	}

	vPkt1 := buildSingleVPkt(
		baseProof1, key1, childKey1.PubKey(), sharedInternal.PubKey(),
	)
	vPkt2 := buildSingleVPkt(
		baseProof2, key2, childKey2.PubKey(), sharedInternal.PubKey(),
	)

	sharedTx := wire.NewMsgTx(2)
	op1 := baseProof1.OutPoint()
	op2 := baseProof2.OutPoint()
	sharedTx.AddTxIn(wire.NewTxIn(&op1, nil, nil))
	sharedTx.AddTxIn(wire.NewTxIn(&op2, nil, nil))
	sharedTx.AddTxOut(wire.NewTxOut(
		1000, bytes.Clone(tapsend.GenesisDummyScript),
	))

	sharedPkt, err := psbt.NewFromUnsignedTx(sharedTx)
	require.NoError(t, err)
	inc1 := baseProof1.InclusionProof
	inc2 := baseProof2.InclusionProof
	sharedPkt.Inputs[0].WitnessUtxo =
		baseProof1.AnchorTx.TxOut[inc1.OutputIndex]
	sharedPkt.Inputs[0].TaprootInternalKey =
		schnorr.SerializePubKey(inc1.InternalKey)
	sharedPkt.Inputs[1].WitnessUtxo =
		baseProof2.AnchorTx.TxOut[inc2.OutputIndex]
	sharedPkt.Inputs[1].TaprootInternalKey =
		schnorr.SerializePubKey(inc2.InternalKey)
	sharedPkt.Outputs[0].TaprootInternalKey =
		schnorr.SerializePubKey(sharedInternal.PubKey())

	require.NoError(t, tapsend.ValidateAnchoredPackets(
		sharedPkt, []*tappsbt.VPacket{vPkt1, vPkt2}, nil,
		vm.SplitTreeVersions(true),
	))
	require.NoError(t, tapsend.CommitPackets(
		sharedPkt, []*tappsbt.VPacket{vPkt1, vPkt2},
	))

	step0Proof1, err := vPkt1.Outputs[0].ProofSuffix.Bytes()
	require.NoError(t, err)
	step0Proof2, err := vPkt2.Outputs[0].ProofSuffix.Bytes()
	require.NoError(t, err)

	path1 := &ProofPath{
		ConfirmedBaseProof: baseFile1,
		Steps:              []ProofPathStep{{TransitionProof: step0Proof1}},
	}
	path2 := &ProofPath{
		ConfirmedBaseProof: baseFile2,
		Steps:              []ProofPathStep{{TransitionProof: step0Proof2}},
	}

	verifier := &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
		},
	}

	// Verifying both paths together succeeds and proves the shared output
	// holds only those two assets.
	summaries, err := VerifyAnchorProofPaths(
		t.Context(), []*ProofPath{path1, path2}, verifier,
	)
	require.NoError(t, err)
	require.Len(t, summaries, 2)

	// Verifying only one of the two paths against the shared tip fails with
	// ErrProofPathPassiveAssets.
	_, err = path1.Verify(t.Context(), verifier)
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)

	// Step 1: spend only leaf 1 from the shared ancestor into an isolated
	// output. Single-path Verify must succeed because intermediate ancestors
	// may hold sibling leaves while the tip itself is isolated.
	childInternal := testPrivateKey(t, 34)
	step0Tip1 := vPkt1.Outputs[0].ProofSuffix
	childVPkt := buildSingleVPkt(
		step0Tip1, childKey1, leafKey1.PubKey(), childInternal.PubKey(),
	)

	sharedOutpoint := wire.OutPoint{
		Hash:  sharedPkt.UnsignedTx.TxHash(),
		Index: 0,
	}
	childTx := wire.NewMsgTx(2)
	childTx.AddTxIn(wire.NewTxIn(&sharedOutpoint, nil, nil))
	childTx.AddTxOut(wire.NewTxOut(
		330, bytes.Clone(tapsend.GenesisDummyScript),
	))

	childPkt, err := psbt.NewFromUnsignedTx(childTx)
	require.NoError(t, err)
	childPkt.Inputs[0].WitnessUtxo = sharedPkt.UnsignedTx.TxOut[0]
	childPkt.Inputs[0].TaprootInternalKey =
		schnorr.SerializePubKey(sharedInternal.PubKey())
	childPkt.Outputs[0].TaprootInternalKey =
		schnorr.SerializePubKey(childInternal.PubKey())

	require.NoError(t, tapsend.CommitPackets(
		childPkt, []*tappsbt.VPacket{childVPkt},
	))
	step1Proof, err := childVPkt.Outputs[0].ProofSuffix.Bytes()
	require.NoError(t, err)

	childPath := &ProofPath{
		ConfirmedBaseProof: baseFile1,
		Steps: []ProofPathStep{
			{TransitionProof: step0Proof1},
			{TransitionProof: step1Proof},
		},
	}
	childSummary, err := childPath.Verify(t.Context(), verifier)
	require.NoError(t, err)
	require.Equal(t, uint16(2), childSummary.Depth)
	require.EqualValues(t, 330, childSummary.AnchorValueSat)
}

func newAssetProofPathBaseWithSeed(t *testing.T, seed byte) (
	[]byte, *proof.Proof, *btcec.PrivateKey) {

	t.Helper()

	var genesisHash chainhash.Hash
	genesisHash[0] = seed
	genesis := asset.Genesis{
		FirstPrevOut: wire.OutPoint{
			Hash:  genesisHash,
			Index: 0,
		},
		Tag:         fmt.Sprintf("seed-%d", seed),
		OutputIndex: 0,
		Type:        asset.Normal,
	}
	scriptKey := testPrivateKey(t, seed+1)
	internalKey := testPrivateKey(t, seed+2)
	amount := uint64(100)
	ver := commitment.TapCommitmentV2
	tapCommitment, assets, err := commitment.Mint(
		&ver, genesis, nil, &commitment.AssetDetails{
			Version: asset.V1,
			Type:    asset.Normal,
			ScriptKey: keychain.KeyDescriptor{
				PubKey: scriptKey.PubKey(),
			},
			Amount: &amount,
		},
	)
	require.NoError(t, err)
	require.Len(t, assets, 1)

	anchorTx := assetProofPathAnchorTx(
		t, genesis.FirstPrevOut, internalKey.PubKey(), tapCommitment,
	)
	proofs, err := proof.NewMintingBlobs(
		&proof.MintParams{
			BaseProofParams: proof.BaseProofParams{
				Block:            assetProofPathBlock(anchorTx),
				BlockHeight:      100,
				Tx:               anchorTx,
				TxIndex:          0,
				OutputIndex:      0,
				InternalKey:      internalKey.PubKey(),
				TaprootAssetRoot: tapCommitment,
			},
			GenesisPoint: genesis.FirstPrevOut,
		}, proof.MockVerifierCtx,
		proof.WithGenOption(proof.WithVersion(proof.TransitionV1)),
	)
	require.NoError(t, err)

	tip, ok := proofs[asset.ToSerialized(assets[0].ScriptKey.PubKey)]
	require.True(t, ok)
	proofFile, err := proof.EncodeAsProofFile(tip)
	require.NoError(t, err)

	return proofFile, tip, scriptKey
}

// TestDeriveUniqueScriptKey checks that DeriveUniqueScriptKey matches the
// builder's uniqueScriptKeyGen output and rejects pre-tweaked external keys.
func TestDeriveUniqueScriptKey(t *testing.T) {
	t.Parallel()

	rawPriv := testPrivateKey(t, 41)
	rawPub := rawPriv.PubKey()
	bip86Pub := txscript.ComputeTaprootKeyNoScript(rawPub)

	rawKeyBytes, err := tapsdk.ParsePubKey(rawPub.SerializeCompressed())
	require.NoError(t, err)
	pubKeyBytes, err := tapsdk.ParsePubKey(bip86Pub.SerializeCompressed())
	require.NoError(t, err)

	base := tapsdk.ScriptKey{
		PubKey: pubKeyBytes,
		KeyDesc: tapsdk.KeyDescriptor{
			RawKeyBytes: rawKeyBytes,
		},
	}

	issuanceA := tapsdk.AssetID{0x11}
	issuanceB := tapsdk.AssetID{0x22}

	gotA, err := DeriveUniqueScriptKey(base, issuanceA)
	require.NoError(t, err)
	gotB, err := DeriveUniqueScriptKey(base, issuanceB)
	require.NoError(t, err)
	require.NotEqual(t, gotA, gotB)

	// Must match uniqueScriptKeyGen used by resolveScriptKeyGen.
	assetKey, err := tapAssetScriptKey(base)
	require.NoError(t, err)
	gen, err := uniqueScriptKeyGen(assetKey)
	require.NoError(t, err)
	expectedA, err := gen(asset.ID(issuanceA))
	require.NoError(t, err)
	expectedPubA, err := tapsdk.ParsePubKey(
		expectedA.PubKey.SerializeCompressed(),
	)
	require.NoError(t, err)
	require.Equal(t, expectedPubA, gotA)

	// Pre-tweaked keys are rejected.
	tweaked := base
	tweaked.TapTweak = []byte{0x01}
	_, err = DeriveUniqueScriptKey(tweaked, issuanceA)
	require.ErrorContains(t, err, "pre-tweaked")
}

// TestVerifyAnchorProofPathsGroupedMultiIssuance builds a real two-issuance
// grouped anchor (two distinct issuance IDs sharing one group key inside one
// Taproot output) and verifies complete-set acceptance, subset/duplicate/
// mismatch rejection, 0-step VerifyAnchorProofPaths isolation without a
// complete-inventory verifier flag, and conflicting alt-leaf rejection.
func TestVerifyAnchorProofPathsGroupedMultiIssuance(t *testing.T) {
	t.Parallel()

	groupPriv := testPrivateKey(t, 50)
	firstPrevOut := wire.OutPoint{Hash: chainhash.Hash{0xaa}, Index: 0}
	anchorGenesis := asset.Genesis{
		FirstPrevOut: firstPrevOut,
		Tag:          "group-tranche-61",
		OutputIndex:  0,
		Type:         asset.Normal,
	}
	makeGroupedAsset := func(seed byte, amount uint64) (
		*asset.Asset, asset.GroupKeyReveal) {

		gen := asset.Genesis{
			FirstPrevOut: firstPrevOut,
			Tag:          fmt.Sprintf("group-tranche-%d", seed),
			OutputIndex:  0,
			Type:         asset.Normal,
		}
		scriptPriv := testPrivateKey(t, seed+10)
		sk := asset.NewScriptKeyBip86(keychain.KeyDescriptor{
			PubKey: scriptPriv.PubKey(),
		})
		ungrouped, err := asset.New(
			gen, amount, 0, 0, sk, nil,
			asset.WithAssetVersion(asset.V1),
		)
		require.NoError(t, err)
		groupKey, _ := asset.RandGroupKeyWithSigner(
			t, groupPriv, anchorGenesis, ungrouped,
		)
		a, err := asset.New(
			gen, amount, 0, 0, sk, groupKey,
			asset.WithAssetVersion(asset.V1),
		)
		require.NoError(t, err)
		var reveal asset.GroupKeyReveal
		if gen == anchorGenesis {
			reveal = asset.NewGroupKeyRevealV0(
				asset.ToSerialized(groupPriv.PubKey()), nil,
			)
		}

		return a, reveal
	}

	asset1, reveal1 := makeGroupedAsset(61, 400)
	asset2, reveal2 := makeGroupedAsset(62, 600)
	require.NotEqual(t, asset1.ID(), asset2.ID())
	require.True(t, asset1.GroupKey.GroupPubKey.IsEqual(
		&asset2.GroupKey.GroupPubKey,
	))

	ver := commitment.TapCommitmentV2
	tapCommitment, err := commitment.FromAssets(&ver, asset1, asset2)
	require.NoError(t, err)

	internalKey := testPrivateKey(t, 63).PubKey()
	anchorTx := assetProofPathAnchorTx(
		t, firstPrevOut, internalKey, tapCommitment,
	)

	encodeLeafProof := func(a *asset.Asset,
		reveal asset.GroupKeyReveal) ([]byte, *proof.Proof) {

		_, proofCommitment, err := tapCommitment.Proof(
			a.TapCommitmentKey(), a.AssetCommitmentKey(),
		)
		require.NoError(t, err)

		gen := a.Genesis
		p := &proof.Proof{
			PrevOut:        anchorTx.TxIn[0].PreviousOutPoint,
			BlockHeader:    assetProofPathBlock(anchorTx).Header,
			BlockHeight:    100,
			AnchorTx:       *anchorTx,
			GenesisReveal:  &gen,
			GroupKeyReveal: reveal,
			TxMerkleProof: proof.TxMerkleProof{
				Nodes: []chainhash.Hash{},
				Bits:  []bool{},
			},
			Asset: *a,
			InclusionProof: proof.TaprootProof{
				OutputIndex: 0,
				InternalKey: internalKey,
				CommitmentProof: &proof.CommitmentProof{
					Proof: *proofCommitment,
				},
			},
		}
		raw, err := proof.EncodeAsProofFile(p)
		require.NoError(t, err)

		return raw, p
	}

	proofFile1, tip1 := encodeLeafProof(asset1, reveal1)
	proofFile2, tip2 := encodeLeafProof(asset2, reveal2)

	// Full set succeeds; either strict subset fails with passive assets.
	inv, err := DeriveConfirmedAnchorInventory(
		[][]byte{proofFile1, proofFile2},
	)
	require.NoError(t, err)
	require.True(t, inv.AnchorAssetInventoryComplete)
	require.Zero(t, inv.PassiveAssetCount)

	_, err = DeriveConfirmedProofInventory(proofFile1)
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)
	_, err = DeriveConfirmedProofInventory(proofFile2)
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)

	// Duplicate proof is rejected.
	_, err = DeriveConfirmedAnchorInventory(
		[][]byte{proofFile1, proofFile1},
	)
	require.ErrorIs(t, err, ErrProofPathInvalid)

	// VerifyAnchorProofPaths succeeds for both leaves even when the
	// verifier does not claim AnchorAssetInventoryComplete, and rejects
	// a single 0-step subset with ErrProofPathPassiveAssets.
	chainOnlyVerifier := &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{},
	}
	summaries, err := VerifyAnchorProofPaths(
		t.Context(),
		[]*ProofPath{
			{ConfirmedBaseProof: proofFile1},
			{ConfirmedBaseProof: proofFile2},
		},
		chainOnlyVerifier,
	)
	require.NoError(t, err)
	require.Len(t, summaries, 2)
	require.True(t, summaries[0].AssetRef.Equivalent(summaries[1].AssetRef))
	require.NotEqual(t, summaries[0].IssuanceID, summaries[1].IssuanceID)
	require.EqualValues(t, 400, summaries[0].Amount)
	require.EqualValues(t, 600, summaries[1].Amount)

	// Single 0-step subset MUST fail even with a chain-only verifier.
	_, err = VerifyAnchorProofPaths(
		t.Context(),
		[]*ProofPath{{ConfirmedBaseProof: proofFile1}},
		chainOnlyVerifier,
	)
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)

	// Standalone ProofPath.Verify with a chain-only verifier fails closed
	// with ErrProofPathUnknownPassiveAssets.
	_, err = (&ProofPath{ConfirmedBaseProof: proofFile1}).Verify(
		t.Context(), chainOnlyVerifier,
	)
	require.ErrorIs(t, err, ErrProofPathUnknownPassiveAssets)

	// A verifier that reports the documented per-proof PassiveAssetCount
	// (1 sibling on a 2-leaf anchor) fails standalone ProofPath.Verify,
	// while VerifyAnchorProofPaths succeeds because it rebuilds the full
	// anchor commitment across all supplied paths.
	siblingReportingVerifier := &testConfirmedProofVerifier{
		result: &ConfirmedProofVerification{
			AnchorAssetInventoryComplete: true,
			PassiveAssetCount:            1,
		},
	}
	_, err = (&ProofPath{ConfirmedBaseProof: proofFile1}).Verify(
		t.Context(), siblingReportingVerifier,
	)
	require.ErrorIs(t, err, ErrProofPathPassiveAssets)
	_, err = VerifyAnchorProofPaths(
		t.Context(),
		[]*ProofPath{
			{ConfirmedBaseProof: proofFile1},
			{ConfirmedBaseProof: proofFile2},
		},
		siblingReportingVerifier,
	)
	require.NoError(t, err)

	// Mismatched anchor outpoints are rejected.
	otherFile, _, _ := newAssetProofPathBaseWithSeed(t, 70)
	_, err = VerifyAnchorProofPaths(
		t.Context(),
		[]*ProofPath{
			{ConfirmedBaseProof: proofFile1},
			{ConfirmedBaseProof: otherFile},
		},
		chainOnlyVerifier,
	)
	require.ErrorIs(t, err, ErrProofPathInvalid)

	// Conflicting alternate leaves under the same key are rejected.
	tip1Copy := *tip1
	tip2Copy := *tip2
	altKey := asset.NewScriptKeyBip86(keychain.KeyDescriptor{
		PubKey: testPrivateKey(t, 75).PubKey(),
	})
	altGen := asset.Genesis{}
	altAssetA, err := asset.New(altGen, 0, 0, 0, altKey, nil)
	require.NoError(t, err)
	altAssetA.PrevWitnesses = []asset.Witness{{
		TxWitness: wire.TxWitness{{0x01}},
	}}
	altAssetB, err := asset.New(altGen, 0, 0, 0, altKey, nil)
	require.NoError(t, err)
	altAssetB.PrevWitnesses = []asset.Witness{{
		TxWitness: wire.TxWitness{{0x02}},
	}}
	require.Equal(
		t, altAssetA.AssetCommitmentKey(),
		altAssetB.AssetCommitmentKey(),
	)
	tip1Copy.AltLeaves = asset.ToAltLeaves([]*asset.Asset{altAssetA})
	tip2Copy.AltLeaves = asset.ToAltLeaves([]*asset.Asset{altAssetB})
	err = verifyAnchorOutputAssets([]*proof.Proof{&tip1Copy, &tip2Copy})
	require.ErrorIs(t, err, ErrProofPathInvalid)
	require.ErrorContains(t, err, "conflicting alternate leaf")
}

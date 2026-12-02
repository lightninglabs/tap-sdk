package embedded

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	tapsdk "github.com/lightninglabs/tap-sdk"
	"github.com/lightninglabs/tap-sdk/customanchor"
	"github.com/lightninglabs/taproot-assets/asset"
	"github.com/lightninglabs/taproot-assets/proof"
	"github.com/lightninglabs/taproot-assets/tapsend"
	"github.com/stretchr/testify/require"
)

// TestDirectBoardingSigHashNoneAndExternalV2Claim exercises the full
// production tap-sdk direct-boarding and external-V2-claim pipeline under
// post-activation proof rules:
//  1. Embedded clients create composed V2 boarding addresses (caller NUMS
//     internal key + 2-leaf TapBranch sibling) via NewAddr.
//  2. An external sender pays Alice (1,200 units across 2 issuances) and Bob
//     (500 units sharing issuance 2); both embedded clients receive and verify
//     the composed outputs via SyncReceives.
//  3. Alice and Bob pre-sign 1-input SIGHASH_NONE witnesses with
//     Client.SignSingleInputSigHashNone before any round exists.
//  4. customanchor.TxBuilder builds a single commitment tx merging both
//     deposits into one 660-sat batch output (2 x 330 sats) using SingleInput
//     isolated 1-input VPackets (including two packets of shared issuance 2).
//  5. customanchor.TxBuilder builds the v3 tree root tx splitting the 660-sat
//     batch into two 330-sat VTXO leaves, merging Alice + Bob's issuance 2.
//  6. Alice claims her 330-sat VTXO directly to an external recipient's V2
//     address via AssetScriptV2Address + PublishTransfer (with zero local
//     anchor wallet); the embedded delivery loop uploads proofs and notifies
//     the external recipient's mailbox, who receives 1,200 units on the
//     330-sat anchor and re-spends them.
func TestDirectBoardingSigHashNoneAndExternalV2Claim(t *testing.T) {
	ctx := t.Context()

	sender, recipient := newSendHarness(t)
	sender.activationHeight = 1
	sender.restart()
	recipient.activationHeight = 1
	recipient.restart()

	defaultCourierURL, err := url.Parse(testCourier)
	require.NoError(t, err)

	// Spin up two lightweight embedded clients (Alice and Bob) that share
	// the test chain and courier, with SendConfig.Dial enabled for V2 claim
	// delivery and SendConfig.Wallet == nil (no local L1 anchor wallet!).
	makeLightClient := func(seed byte) *testHarness {
		keys := newTestKeyRing(seed)
		store := NewMemoryStore()
		h := &testHarness{
			t:                t,
			chain:            sender.chain,
			courier:          sender.courier,
			store:            store,
			keys:             keys,
			activationHeight: 1,
		}
		client, err := NewClient(&Config{
			Network:               tapsdk.NetworkRegtest,
			Store:                 store,
			KeyRing:               NewLocalKeyRing(keys),
			Signer:                NewKeyRingSigner(keys),
			Chain:                 h.chain,
			ProofActivationHeight: 1,
			Receive: &ReceiveConfig{
				Store:          store,
				Keys:           NewKeyRingReceiveKeys(keys),
				Dial:           h.courier.dial,
				DefaultCourier: defaultCourierURL,
			},
			Send: &SendConfig{
				Dial: h.courier.dial,
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		h.client = client
		h.wallet = tapsdk.NewWallet(client, tapsdk.NetworkRegtest)
		return h
	}

	alice := makeLightClient(11)
	bob := makeLightClient(22)

	// Mint two issuances of one grouped fungible asset in sender's wallet.
	groupPriv := newTestKeyRing(4).privKey(1, 0)
	issuances := sender.receiveIssuances(groupPriv, 1000, 1000)
	groupRef := issuances[0].ref
	require.Equal(t, groupRef, issuances[1].ref)
	require.NotEqual(t, issuances[0].assetID, issuances[1].assetID)

	// Standard BIP-341 NUMS point (H).
	numsBytes, err := hex.DecodeString(
		"0250929b74c1a04954b78b4b6035e97a5e078a5a0f28ec96d547bfee9ace803ac0",
	)
	require.NoError(t, err)
	numsPub, err := tapsdk.ParsePubKey(numsBytes)
	require.NoError(t, err)
	numsKey, err := btcec.ParsePubKey(numsBytes)
	require.NoError(t, err)

	operatorKey := newTestKeyRing(99).privKey(1, 0).PubKey()

	type boardingState struct {
		harness     *testHarness
		ownerPriv   *btcec.PrivateKey
		collabLeaf  txscript.TapLeaf
		exitLeaf    txscript.TapLeaf
		sibling     []byte
		leaves      []tapsdk.TapLeaf
		addr        *tapsdk.Address
		outpoint    wire.OutPoint
		anchorOut   *wire.TxOut
		proofFiles  map[asset.ID][]byte
		amounts     map[asset.ID]uint64
		sigNoneWits map[asset.ID][][]byte
	}

	boardDepositor := func(h *testHarness, seed byte,
		amount uint64, wantLeaves int) *boardingState {

		ownerPriv := newTestKeyRing(seed).privKey(1, 0)
		ownerKey := ownerPriv.PubKey()
		collabScript, err := txscript.NewScriptBuilder().
			AddData(schnorr.SerializePubKey(ownerKey)).
			AddOp(txscript.OP_CHECKSIGVERIFY).
			AddData(schnorr.SerializePubKey(operatorKey)).
			AddOp(txscript.OP_CHECKSIG).
			Script()
		require.NoError(t, err)
		exitScript, err := txscript.NewScriptBuilder().
			AddInt64(512).
			AddOp(txscript.OP_CHECKSEQUENCEVERIFY).
			AddOp(txscript.OP_DROP).
			AddData(schnorr.SerializePubKey(ownerKey)).
			AddOp(txscript.OP_CHECKSIG).
			Script()
		require.NoError(t, err)

		leaves := []tapsdk.TapLeaf{
			{Script: collabScript},
			{Script: exitScript},
		}
		siblingBytes, err := customanchor.EncodeTapscriptSibling(
			customanchor.TapscriptPlan{TapLeaves: leaves},
		)
		require.NoError(t, err)

		// Create a composed V2 boarding address via embedded NewAddr!
		addr, err := h.client.NewAddr(ctx, &tapsdk.NewAddressRequest{
			AssetRef: groupRef,
			InternalKey: &tapsdk.KeyDescriptor{
				RawKeyBytes: numsPub,
			},
			TapscriptSibling: siblingBytes,
		})
		require.NoError(t, err)
		require.Equal(t, numsPub, addr.InternalKey)
		require.Equal(t, siblingBytes, addr.TapscriptSibling)

		// External sender pays the composed V2 boarding address directly!
		txid := sender.sendToAddress(addr.Encoded, amount)
		sender.chain.mine(t)
		sender.waitTransfer(txid, TransferConfirmed)
		sender.waitDelivered(txid)

		// Depositor syncs receives via embedded mailbox & verifies proof!
		require.NoError(t, h.client.SyncReceives(ctx))

		utxos, err := h.client.ListUtxos(ctx, &tapsdk.ListUtxosRequest{})
		require.NoError(t, err)
		op := wire.OutPoint{Hash: txid, Index: 0}
		managed, ok := utxos[op.String()]
		require.True(t, ok, "missing boarded anchor %v", op)
		require.Len(t, managed.Assets, wantLeaves)

		st := &boardingState{
			harness:     h,
			ownerPriv:   ownerPriv,
			collabLeaf:  txscript.NewBaseTapLeaf(collabScript),
			exitLeaf:    txscript.NewBaseTapLeaf(exitScript),
			sibling:     siblingBytes,
			leaves:      leaves,
			addr:        addr,
			outpoint:    op,
			proofFiles:  make(map[asset.ID][]byte, wantLeaves),
			amounts:     make(map[asset.ID]uint64, wantLeaves),
			sigNoneWits: make(map[asset.ID][][]byte, wantLeaves),
		}
		for _, rec := range managed.Assets {
			pf, err := h.client.ExportProof(
				ctx, tapsdk.AssetRefFromAssetID(rec.Genesis.IssuanceID),
				rec.ScriptKey.PubKey, &managed.OutPoint,
			)
			require.NoError(t, err)

			decoded, err := proof.DecodeFile(pf.RawProofFile)
			require.NoError(t, err)
			tip, err := decoded.LastProof()
			require.NoError(t, err)
			st.anchorOut = tip.AnchorTx.TxOut[tip.InclusionProof.OutputIndex]

			id := tip.Asset.ID()
			st.proofFiles[id] = pf.RawProofFile
			st.amounts[id] = tip.Asset.Amount

			// Pre-sign 1-input SIGHASH_NONE witness before any round exists!
			wit, err := h.client.SignSingleInputSigHashNone(ctx, pf.RawProofFile)
			require.NoError(t, err)
			require.NoError(
				t,
				customanchor.VerifySingleInputSigHashNoneWitness(
					pf.RawProofFile, wit,
				),
			)
			st.sigNoneWits[id] = wit
		}

		// Verify multi-leaf anchor inventory derivation passes cleanly!
		allProofs := make([][]byte, 0, len(st.proofFiles))
		for _, raw := range st.proofFiles {
			allProofs = append(allProofs, raw)
		}
		inv, err := customanchor.DeriveConfirmedAnchorInventory(allProofs)
		require.NoError(t, err)
		require.True(t, inv.AnchorAssetInventoryComplete)
		require.Zero(t, inv.PassiveAssetCount)

		return st
	}

	aliceBoard := boardDepositor(alice, 31, 1200, 2)
	bobBoard := boardDepositor(bob, 32, 500, 1)

	require.Len(t, aliceBoard.proofFiles, 2)
	require.Len(t, bobBoard.proofFiles, 1)

	// Helper to locate a proof update blob for a committed output.
	proofBlobFor := func(pkg *customanchor.TransferPackage,
		out customanchor.AssetOutputSummary) []byte {

		for _, pu := range pkg.ProofUpdates {
			if pu.PacketRole == out.PacketRole &&
				pu.PacketIndex == out.PacketIndex &&
				pu.VirtualOutputIndex == out.VirtualOutputIndex {

				return pu.ProofBlob
			}
		}
		t.Fatalf("missing proof update for output %s pkt=%d vout=%d",
			out.LogicalOutputID, out.PacketIndex, out.VirtualOutputIndex)
		return nil
	}

	// 4. Build the round commitment tx via customanchor.TxBuilder using
	// SingleInput: true isolated 1-input VPackets into ONE 660-sat batch
	// output (2 x 330 sats)!
	const carrierFloorSat = 330

	batchInternalKey := newTestKeyRing(50).privKey(1, 0).PubKey()
	batchInternalPub, err := tapsdk.ParsePubKey(
		batchInternalKey.SerializeCompressed(),
	)
	require.NoError(t, err)
	sweepScript, err := txscript.NewScriptBuilder().
		AddInt64(1024).
		AddOp(txscript.OP_CHECKSEQUENCEVERIFY).
		AddOp(txscript.OP_DROP).
		AddData(schnorr.SerializePubKey(operatorKey)).
		AddOp(txscript.OP_CHECKSIG).
		Script()
	require.NoError(t, err)
	opTrueBaseDigest := sha256.Sum256([]byte("direct-board-batch-optrue"))
	_, opTrueBaseKey := btcec.PrivKeyFromBytes(opTrueBaseDigest[:])
	opTrueBasePub, err := tapsdk.ParsePubKey(opTrueBaseKey.SerializeCompressed())
	require.NoError(t, err)

	commitTx := wire.NewMsgTx(2)
	commitTx.AddTxIn(wire.NewTxIn(&aliceBoard.outpoint, nil, nil))
	commitTx.AddTxIn(wire.NewTxIn(&bobBoard.outpoint, nil, nil))
	commitTx.AddTxOut(wire.NewTxOut(
		2*carrierFloorSat, bytes.Clone(tapsend.GenesisDummyScript),
	))
	commitPkt, err := psbt.NewFromUnsignedTx(commitTx)
	require.NoError(t, err)
	commitPkt.Inputs[0].WitnessUtxo = aliceBoard.anchorOut
	commitPkt.Inputs[0].TaprootInternalKey = schnorr.SerializePubKey(numsKey)
	commitPkt.Inputs[1].WitnessUtxo = bobBoard.anchorOut
	commitPkt.Inputs[1].TaprootInternalKey = schnorr.SerializePubKey(numsKey)
	var commitBuf bytes.Buffer
	require.NoError(t, commitPkt.Serialize(&commitBuf))

	var commitInputs []customanchor.AssetInput
	addInputs := func(prefix string, st *boardingState) {
		for id, raw := range st.proofFiles {
			commitInputs = append(commitInputs, customanchor.AssetInput{
				ID:        prefix + "-" + hex.EncodeToString(id[:4]),
				AssetRef:  groupRef,
				Amount:    st.amounts[id],
				ProofFile: raw,
				Witness: customanchor.AssetWitnessPlan{
					Mode:        customanchor.AssetWitnessCallerProvided,
					Stack:       st.sigNoneWits[id],
					SingleInput: true,
				},
			})
		}
	}
	addInputs("alice", aliceBoard)
	addInputs("bob", bobBoard)
	require.Len(t, commitInputs, 3)

	builder := customanchor.NewTxBuilder(sender.wallet)
	commitReq := &customanchor.Request{
		Inputs: commitInputs,
		Outputs: []customanchor.AssetOutput{{
			ID:                "batch-output",
			AssetRef:          groupRef,
			Amount:            1700,
			AnchorOutputIndex: 0,
			AnchorValueSat:    2 * carrierFloorSat,
			Script: customanchor.AssetScriptPlan{
				Mode: customanchor.AssetScriptOPTrue,
				OPTrue: &customanchor.AssetOPTrueScriptPlan{
					InternalKey: tapsdk.KeyDescriptor{
						RawKeyBytes: opTrueBasePub,
					},
				},
			},
			Anchor: customanchor.OutputPlan{
				InternalKey: tapsdk.InternalKey{PubKey: batchInternalPub},
				Tapscript: customanchor.TapscriptPlan{
					TapLeaves: []tapsdk.TapLeaf{{Script: sweepScript}},
				},
			},
		}},
		AnchorPSBT: commitBuf.Bytes(),
		Funding: customanchor.FundingPlan{
			Mode:              customanchor.FundingCallerFundedExact,
			CallerFundedExact: &customanchor.CallerFundedExact{},
		},
		PassiveAssets: customanchor.PassiveAssets{
			Policy: customanchor.PassiveReject,
		},
		LossPolicy: customanchor.LossPolicy{Mode: customanchor.LossReject},
		SigningPlans: []customanchor.InputSigningPlan{
			{InputIndex: 0, CallerSigned: &customanchor.CallerSignedPlan{}},
			{InputIndex: 1, CallerSigned: &customanchor.CallerSignedPlan{}},
		},
	}

	commitPlan, err := builder.Build(ctx, commitReq)
	require.NoError(t, err)
	require.Len(t, commitPlan.ActiveVirtualPSBTs(), 3)
	require.Len(t, commitPlan.Outputs(), 3)

	committedBatch, err := commitPlan.Commit(ctx, customanchor.CommitOptions{})
	require.NoError(t, err)
	batchAnchorPkt, err := psbt.NewFromRawBytes(
		bytes.NewReader(committedBatch.AnchorPsbt), false,
	)
	require.NoError(t, err)
	commitBlock, commitHeight := sender.chain.mine(t, batchAnchorPkt.UnsignedTx)
	batchOutpoint := wire.OutPoint{
		Hash:  batchAnchorPkt.UnsignedTx.TxHash(),
		Index: 0,
	}

	batchProofByKey := make(map[tapsdk.PubKey][]byte, 3)
	batchOutputs := committedBatch.Outputs
	require.Len(t, batchOutputs, 3)
	commitInputsByPacket := make(map[uint32]customanchor.AssetInputSummary)
	for _, in := range committedBatch.Inputs {
		commitInputsByPacket[in.PacketIndex] = in
	}

	for _, out := range batchOutputs {
		require.NotNil(t, out.OPTrueSpend)
		in := commitInputsByPacket[out.PacketIndex]
		var suffix proof.Proof
		require.NoError(
			t, suffix.Decode(bytes.NewReader(proofBlobFor(committedBatch, out))),
		)
		require.NoError(t, suffix.UpdateTransitionProof(&proof.BaseProofParams{
			Block:       commitBlock,
			BlockHeight: commitHeight,
			Tx:          batchAnchorPkt.UnsignedTx,
			TxIndex:     1,
		}))
		baseFile, err := proof.DecodeFile(in.ProofSource.Blob)
		require.NoError(t, err)
		require.NoError(t, baseFile.AppendProof(suffix))
		_, err = baseFile.Verify(ctx, sender.client.engine.verifierCtx(ctx))
		require.NoError(t, err)

		var raw bytes.Buffer
		require.NoError(t, baseFile.Encode(&raw))
		batchProofByKey[out.ScriptKey] = raw.Bytes()
	}

	// 5. Tree root tx via customanchor.TxBuilder: spends the 660-sat batch
	// output into TWO 330-sat VTXO leaves (+ P2A), merging Alice + Bob's
	// shared issuance 2 into a single VPacket!
	p2aScript := []byte{0x51, 0x02, 0x4e, 0x73}
	treeTx := wire.NewMsgTx(3)
	treeTx.AddTxIn(wire.NewTxIn(&batchOutpoint, nil, nil))
	treeTx.AddTxOut(wire.NewTxOut(
		carrierFloorSat, bytes.Clone(tapsend.GenesisDummyScript),
	))
	treeTx.AddTxOut(wire.NewTxOut(
		carrierFloorSat, bytes.Clone(tapsend.GenesisDummyScript),
	))
	treeTx.AddTxOut(wire.NewTxOut(0, p2aScript))
	treePkt, err := psbt.NewFromUnsignedTx(treeTx)
	require.NoError(t, err)
	treePkt.Inputs[0].WitnessUtxo = batchAnchorPkt.UnsignedTx.TxOut[0]
	treePkt.Inputs[0].TaprootInternalKey = schnorr.SerializePubKey(
		batchInternalKey,
	)
	var treeBuf bytes.Buffer
	require.NoError(t, treePkt.Serialize(&treeBuf))

	treeInputs := make([]customanchor.AssetInput, 0, len(batchOutputs))
	for idx, out := range batchOutputs {
		treeInputs = append(treeInputs, customanchor.AssetInput{
			ID:        out.LogicalOutputID + "-" + hex.EncodeToString([]byte{byte(idx)}),
			AssetRef:  groupRef,
			Amount:    out.Amount,
			ProofFile: batchProofByKey[out.ScriptKey],
			Witness: customanchor.AssetWitnessPlan{
				Mode: customanchor.AssetWitnessCallerProvided,
				Stack: [][]byte{
					out.OPTrueSpend.LeafScript,
					out.OPTrueSpend.ControlBlock,
				},
			},
		})
	}

	aliceLeafDigest := sha256.Sum256([]byte("vtxo-leaf-alice"))
	_, aliceLeafKey := btcec.PrivKeyFromBytes(aliceLeafDigest[:])
	aliceLeafPub, err := tapsdk.ParsePubKey(aliceLeafKey.SerializeCompressed())
	require.NoError(t, err)
	bobLeafDigest := sha256.Sum256([]byte("vtxo-leaf-bob"))
	_, bobLeafKey := btcec.PrivKeyFromBytes(bobLeafDigest[:])
	bobLeafPub, err := tapsdk.ParsePubKey(bobLeafKey.SerializeCompressed())
	require.NoError(t, err)

	const (
		aliceVTXOID = "vtxo-alice"
		bobVTXOID   = "vtxo-bob"
	)

	treePlan, err := builder.Build(ctx, &customanchor.Request{
		Inputs: treeInputs,
		Outputs: []customanchor.AssetOutput{
			{
				ID:                aliceVTXOID,
				AssetRef:          groupRef,
				Amount:            1200,
				AnchorOutputIndex: 0,
				AnchorValueSat:    carrierFloorSat,
				Script: customanchor.AssetScriptPlan{
					Mode: customanchor.AssetScriptOPTrue,
					OPTrue: &customanchor.AssetOPTrueScriptPlan{
						InternalKey: tapsdk.KeyDescriptor{
							RawKeyBytes: aliceLeafPub,
						},
					},
				},
				Anchor: customanchor.OutputPlan{
					InternalKey: tapsdk.InternalKey{PubKey: numsPub},
					Tapscript: customanchor.TapscriptPlan{
						TapLeaves: aliceBoard.leaves,
					},
				},
			},
			{
				ID:                bobVTXOID,
				AssetRef:          groupRef,
				Amount:            500,
				AnchorOutputIndex: 1,
				AnchorValueSat:    carrierFloorSat,
				Script: customanchor.AssetScriptPlan{
					Mode: customanchor.AssetScriptOPTrue,
					OPTrue: &customanchor.AssetOPTrueScriptPlan{
						InternalKey: tapsdk.KeyDescriptor{
							RawKeyBytes: bobLeafPub,
						},
					},
				},
				Anchor: customanchor.OutputPlan{
					InternalKey: tapsdk.InternalKey{PubKey: numsPub},
					Tapscript: customanchor.TapscriptPlan{
						TapLeaves: bobBoard.leaves,
					},
				},
			},
		},
		AnchorPSBT: treeBuf.Bytes(),
		Funding: customanchor.FundingPlan{
			Mode: customanchor.FundingExternalP2AFeeBump,
			ExternalP2AFeeBump: &customanchor.ExternalP2AFeeBump{
				P2AOutputIndex: 2,
			},
		},
		PassiveAssets: customanchor.PassiveAssets{
			Policy: customanchor.PassiveReject,
		},
		LossPolicy: customanchor.LossPolicy{Mode: customanchor.LossReject},
		SigningPlans: []customanchor.InputSigningPlan{
			{InputIndex: 0, CallerSigned: &customanchor.CallerSignedPlan{}},
		},
	})
	require.NoError(t, err)
	require.Len(t, treePlan.ActiveVirtualPSBTs(), 2)

	committedTree, err := treePlan.Commit(ctx, customanchor.CommitOptions{})
	require.NoError(t, err)
	treeAnchorPkt, err := psbt.NewFromRawBytes(
		bytes.NewReader(committedTree.AnchorPsbt), false,
	)
	require.NoError(t, err)
	treeBlock, treeHeight := sender.chain.mine(t, treeAnchorPkt.UnsignedTx)
	aliceVTXOOutpoint := wire.OutPoint{
		Hash:  treeAnchorPkt.UnsignedTx.TxHash(),
		Index: 0,
	}

	treeInputsByPacket := make(map[uint32][]customanchor.AssetInputSummary)
	for _, in := range committedTree.Inputs {
		treeInputsByPacket[in.PacketIndex] = append(
			treeInputsByPacket[in.PacketIndex], in,
		)
	}

	var aliceClaimInputs []customanchor.AssetInput
	var aliceClaimProofFiles [][]byte
	var aliceVTXOAssetRoot, aliceVTXOMerkleRoot tapsdk.Hash
	for _, out := range committedTree.Outputs {
		if out.LogicalOutputID != aliceVTXOID {
			continue
		}
		aliceVTXOAssetRoot = out.TaprootAssetRoot
		aliceVTXOMerkleRoot = out.TaprootMerkleRoot
		var suffix proof.Proof
		require.NoError(
			t, suffix.Decode(bytes.NewReader(proofBlobFor(committedTree, out))),
		)
		require.NoError(t, suffix.UpdateTransitionProof(&proof.BaseProofParams{
			Block:       treeBlock,
			BlockHeight: treeHeight,
			Tx:          treeAnchorPkt.UnsignedTx,
			TxIndex:     1,
		}))

		pktInputs := treeInputsByPacket[out.PacketIndex]
		var baseFile *proof.File
		for _, in := range pktInputs {
			f, err := proof.DecodeFile(in.ProofSource.Blob)
			require.NoError(t, err)
			if in.VirtualInputIndex == 0 {
				baseFile = f
			} else {
				suffix.AdditionalInputs = append(suffix.AdditionalInputs, *f)
			}
		}
		require.NotNil(t, baseFile)
		require.NoError(t, baseFile.AppendProof(suffix))
		_, err = baseFile.Verify(ctx, sender.client.engine.verifierCtx(ctx))
		require.NoError(t, err)

		var raw bytes.Buffer
		require.NoError(t, baseFile.Encode(&raw))
		aliceClaimProofFiles = append(aliceClaimProofFiles, raw.Bytes())
		aliceClaimInputs = append(aliceClaimInputs, customanchor.AssetInput{
			ID:        "claim-" + hex.EncodeToString(out.IssuanceID[:4]),
			AssetRef:  groupRef,
			Amount:    out.Amount,
			ProofFile: raw.Bytes(),
			Witness: customanchor.AssetWitnessPlan{
				Mode: customanchor.AssetWitnessCallerProvided,
				Stack: [][]byte{
					out.OPTrueSpend.LeafScript,
					out.OPTrueSpend.ControlBlock,
				},
			},
		})
	}
	require.NotEmpty(t, aliceClaimInputs)

	// Also verify the unconfirmed ProofPaths for BOTH vtxo-alice and
	// vtxo-bob (including the merged issuance 2 where both spine and
	// co-input live inside batchOutpoint under distinct isolated OP_TRUE
	// script keys).
	batchPathByKey := make(
		map[tapsdk.PubKey]*customanchor.ProofPath, len(batchOutputs),
	)
	for _, out := range batchOutputs {
		in := commitInputsByPacket[out.PacketIndex]
		batchPathByKey[out.ScriptKey] = &customanchor.ProofPath{
			ConfirmedBaseProof: bytes.Clone(in.ProofSource.Blob),
			Steps: []customanchor.ProofPathStep{{
				TransitionProof: proofBlobFor(committedBatch, out),
			}},
		}
	}
	batchPathByInputID := make(
		map[string]*customanchor.ProofPath, len(batchOutputs),
	)
	for idx, out := range batchOutputs {
		id := out.LogicalOutputID + "-" + hex.EncodeToString([]byte{byte(idx)})
		batchPathByInputID[id] = batchPathByKey[out.ScriptKey]
	}
	pathsByOutput := make(map[string][]*customanchor.ProofPath)
	expectedAmounts := make(map[string][]uint64)
	var sawMerged bool
	for _, out := range committedTree.Outputs {
		pktInputs := treeInputsByPacket[out.PacketIndex]
		if len(pktInputs) > 1 {
			sawMerged = true
		}
		var primary *customanchor.ProofPath
		var coPaths []*customanchor.ProofPath
		for _, in := range pktInputs {
			bp := batchPathByInputID[in.LogicalInputID]
			require.NotNil(t, bp)
			if in.VirtualInputIndex == 0 {
				primary = bp.Clone()
			} else {
				coPaths = append(coPaths, bp.Clone())
			}
		}
		require.NotNil(t, primary)
		primary.Steps = append(primary.Steps, customanchor.ProofPathStep{
			TransitionProof: proofBlobFor(committedTree, out),
			CoInputPaths:    coPaths,
		})
		pathsByOutput[out.LogicalOutputID] = append(
			pathsByOutput[out.LogicalOutputID], primary,
		)
		expectedAmounts[out.LogicalOutputID] = append(
			expectedAmounts[out.LogicalOutputID], out.Amount,
		)
	}
	require.True(t, sawMerged, "expected a merged shared-outpoint ProofPath")
	pathVerifier := &directBoardingPathVerifier{
		client: sender.client,
	}
	for _, outID := range []string{aliceVTXOID, bobVTXOID} {
		summaries, err := customanchor.VerifyAnchorProofPaths(
			ctx, pathsByOutput[outID], pathVerifier,
		)
		require.NoError(t, err)
		require.Len(t, summaries, len(expectedAmounts[outID]))
		for i, wantAmt := range expectedAmounts[outID] {
			require.Equal(t, wantAmt, summaries[i].Amount)
		}
	}

	// 6. Unilateral claim directly to external recipient's V2 address via
	// AssetScriptV2Address + PublishTransfer on Alice's lightweight
	// embedded client (NO local anchor wallet)!
	externalAddr, err := recipient.wallet.NewReceiveAddress(ctx, groupRef)
	require.NoError(t, err)

	claimTx := wire.NewMsgTx(3)
	claimTxIn := wire.NewTxIn(&aliceVTXOOutpoint, nil, nil)
	claimTxIn.Sequence = 512
	claimTx.AddTxIn(claimTxIn)
	claimTx.AddTxOut(wire.NewTxOut(
		carrierFloorSat, bytes.Clone(tapsend.GenesisDummyScript),
	))
	claimTx.AddTxOut(wire.NewTxOut(0, p2aScript))
	claimPkt, err := psbt.NewFromUnsignedTx(claimTx)
	require.NoError(t, err)
	claimPkt.Inputs[0].WitnessUtxo = treeAnchorPkt.UnsignedTx.TxOut[0]
	claimPkt.Inputs[0].TaprootInternalKey = schnorr.SerializePubKey(numsKey)
	var claimBuf bytes.Buffer
	require.NoError(t, claimPkt.Serialize(&claimBuf))

	aliceBuilder := customanchor.NewTxBuilder(alice.wallet)
	claimPlan, err := aliceBuilder.Build(ctx, &customanchor.Request{
		Inputs: aliceClaimInputs,
		Outputs: []customanchor.AssetOutput{{
			ID:                "external-claim",
			AssetRef:          groupRef,
			Amount:            1200,
			AnchorOutputIndex: 0,
			AnchorValueSat:    carrierFloorSat,
			Script: customanchor.AssetScriptPlan{
				Mode: customanchor.AssetScriptV2Address,
				V2Address: &customanchor.AssetV2AddressScriptPlan{
					Address: externalAddr.Encoded,
				},
			},
		}},
		AnchorPSBT: claimBuf.Bytes(),
		Funding: customanchor.FundingPlan{
			Mode: customanchor.FundingExternalP2AFeeBump,
			ExternalP2AFeeBump: &customanchor.ExternalP2AFeeBump{
				P2AOutputIndex: 1,
			},
		},
		PassiveAssets: customanchor.PassiveAssets{
			Policy: customanchor.PassiveReject,
		},
		LossPolicy: customanchor.LossPolicy{Mode: customanchor.LossReject},
		SigningPlans: []customanchor.InputSigningPlan{
			{InputIndex: 0, CallerSigned: &customanchor.CallerSignedPlan{}},
		},
	})
	require.NoError(t, err)

	committedClaim, err := claimPlan.Commit(ctx, customanchor.CommitOptions{})
	require.NoError(t, err)
	finalClaimPkt, err := psbt.NewFromRawBytes(
		bytes.NewReader(committedClaim.AnchorPsbt), false,
	)
	require.NoError(t, err)

	// Sign the real Bitcoin CSV-exit tapscript spend of Alice's composed
	// VTXO output (TapBranch(TapAssetRoot, TapBranch(collab, exit)))!
	prevOut := finalClaimPkt.Inputs[0].WitnessUtxo
	prevFetcher := txscript.NewCannedPrevOutputFetcher(
		prevOut.PkScript, prevOut.Value,
	)
	sigHashes := txscript.NewTxSigHashes(finalClaimPkt.UnsignedTx, prevFetcher)
	sigHash, err := txscript.CalcTapscriptSignaturehash(
		sigHashes, txscript.SigHashDefault, finalClaimPkt.UnsignedTx, 0,
		prevFetcher, aliceBoard.exitLeaf,
	)
	require.NoError(t, err)
	btcSig, err := schnorr.Sign(aliceBoard.ownerPriv, sigHash)
	require.NoError(t, err)

	// Build Taproot control block for exitLeaf inside
	// TapBranch(assetRootHash, TapBranch(collabLeaf, exitLeaf)).
	collabHash := aliceBoard.collabLeaf.TapHash()
	inclusionProof := append([]byte(nil), collabHash[:]...)
	inclusionProof = append(inclusionProof, aliceVTXOAssetRoot[:]...)
	outKey := txscript.ComputeTaprootOutputKey(numsKey, aliceVTXOMerkleRoot[:])
	outKeyIsOdd := outKey.SerializeCompressed()[0] == 0x03
	cb := txscript.ControlBlock{
		InternalKey:     numsKey,
		OutputKeyYIsOdd: outKeyIsOdd,
		LeafVersion:     aliceBoard.exitLeaf.LeafVersion,
		InclusionProof:  inclusionProof,
	}
	cbBytes, err := cb.ToBytes()
	require.NoError(t, err)

	var btcWitnessBuf bytes.Buffer
	require.NoError(
		t, psbt.WriteTxWitness(&btcWitnessBuf, wire.TxWitness{
			btcSig.Serialize(),
			aliceBoard.exitLeaf.Script,
			cbBytes,
		}),
	)
	finalClaimPkt.Inputs[0].FinalScriptWitness = btcWitnessBuf.Bytes()
	var finalClaimBuf bytes.Buffer
	require.NoError(t, finalClaimPkt.Serialize(&finalClaimBuf))

	// PublishTransfer records the transfer AND schedules automatic V2
	// courier proof upload + mailbox announcement upon confirmation!
	claimTxID := finalClaimPkt.UnsignedTx.TxHash()
	_, err = customanchor.PublishTransfer(
		ctx, alice.wallet, committedClaim, finalClaimBuf.Bytes(),
		customanchor.WithInputProofFiles(aliceClaimProofFiles...),
	)
	require.NoError(t, err)

	// Confirm the 330-sat claim tx on chain; wait for Alice's embedded engine
	// to confirm and deliver proofs to externalAddr's courier!
	sender.chain.mine(t, finalClaimPkt.UnsignedTx)
	alice.waitTransfer(claimTxID, TransferConfirmed)
	alice.waitDelivered(claimTxID)

	// External recipient syncs its mailbox, receives all 1,200 units on the
	// 330-sat anchor, and spends them onward to a new V2 address!
	require.NoError(t, recipient.client.SyncReceives(ctx))
	bal, err := recipient.wallet.GetBalance(ctx, groupRef)
	require.NoError(t, err)
	require.EqualValues(t, 1200, bal)

	backAddr, err := sender.wallet.NewReceiveAddress(ctx, groupRef)
	require.NoError(t, err)
	backTxid := recipient.sendToAddress(backAddr.Encoded, 1200)
	sender.chain.mine(t)
	recipient.waitTransfer(backTxid, TransferConfirmed)
	recipient.waitDelivered(backTxid)
	require.NoError(t, sender.client.SyncReceives(ctx))
}

type directBoardingPathVerifier struct {
	client *Client
}

func (v *directBoardingPathVerifier) VerifyConfirmedProof(ctx context.Context,
	proofFile []byte) (*customanchor.ConfirmedProofVerification, error) {

	file, err := proof.DecodeFile(proofFile)
	if err != nil {
		return nil, err
	}
	if _, err := file.Verify(
		ctx, v.client.engine.verifierCtx(ctx),
	); err != nil {
		return nil, err
	}

	return &customanchor.ConfirmedProofVerification{
		AnchorAssetInventoryComplete: true,
	}, nil
}

func (v *directBoardingPathVerifier) VerifyUnconfirmedAnchor(context.Context,
	customanchor.UnconfirmedAnchorVerification) error {

	return nil
}
